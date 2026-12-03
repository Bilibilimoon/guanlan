package api

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

// 历史导出：异步任务 + 时间段裁剪。
//
// 旧实现用 VACUUM INTO 把整个库（30 天 L0 + 180 天 L1 + 365 天 L2）复制一份
// 直接下载，既慢（生成阶段要复制 ~100MB）又不支持时间段，且走 gzip 中间件
// 导致浏览器拿不到 Content-Length、无法显示原生下载进度。现在：
//   - POST /api/history/export {start,end} 创建后台任务，立即返回任务 id；
//   - GET  /api/history/export/status?id=  轮询生成进度（行数/字节）；
//   - GET  /api/history/export/download?id= 生成完成后原生下载（Content-Length，
//     不压缩），下载结束自动清理临时库与任务。
const (
	exportJobTTL   = 30 * time.Minute
	exportMaxRows  = 40_000_000
	exportMaxBytes = int64(2 << 30) // 2GB
)

type exportJob struct {
	id      string
	path    string
	start   int64
	end     int64
	status  string // running | done | error
	stage   string
	done    int64
	total   int64
	bytes   int64
	err     string
	created time.Time
}

func newExportID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

func fileSize(p string) int64 {
	if fi, err := os.Stat(p); err == nil {
		return fi.Size()
	}
	return 0
}

// historyExportStart POST：创建导出任务。body 可空（全量），或 {"start":unix,"end":unix}。
func (s *Server) historyExportStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method"}`, http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Requested-With") != "guanlan" {
		http.Error(w, `{"error":"csrf"}`, http.StatusForbidden)
		return
	}
	var req struct {
		Start int64 `json:"start"`
		End   int64 `json:"end"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && err != io.EOF {
			http.Error(w, `{"error":"bad_request"}`, http.StatusBadRequest)
			return
		}
	}
	now := time.Now().Unix()
	end := req.End
	if end <= 0 || end > now {
		end = now
	}
	start := req.Start
	if start < 0 {
		start = 0
	}
	if start > 0 && start >= end {
		http.Error(w, `{"error":"bad_range"}`, http.StatusBadRequest)
		return
	}

	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	s.pruneExportsLocked(now)
	for _, j := range s.exports {
		if j.status == "running" {
			http.Error(w, `{"error":"busy"}`, http.StatusConflict)
			return
		}
	}
	id := newExportID()
	tmp := filepath.Join(filepath.Dir(s.opt.DbPath), "guanlan-export-"+id+".tmp.db")
	os.Remove(tmp)
	job := &exportJob{
		id: id, path: tmp, start: start, end: end,
		status: "running", stage: "count", created: time.Now(),
	}
	s.exports[id] = job
	go s.runExport(job)

	writeJSON(w, map[string]any{"id": id, "start": start, "end": end})
}

func (s *Server) runExport(job *exportJob) {
	defer func() {
		if rec := recover(); rec != nil {
			s.exportFail(job.id, fmt.Sprintf("panic: %v", rec))
		}
	}()
	if err := s.buildExport(job); err != nil {
		s.exportFail(job.id, err.Error())
	}
}

func (s *Server) exportUpdate(id string, fn func(*exportJob)) {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	if j := s.exports[id]; j != nil {
		fn(j)
	}
}

func (s *Server) exportFail(id, msg string) {
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	if j := s.exports[id]; j != nil {
		j.status = "error"
		j.stage = "error"
		j.err = msg
		os.Remove(j.path)
	}
}

// pruneExportsLocked 清理超时任务（调用方需持有 exportMu）。
func (s *Server) pruneExportsLocked(now int64) {
	for id, j := range s.exports {
		if j.status != "running" && now-j.created.Unix() > int64(exportJobTTL.Seconds()) {
			os.Remove(j.path)
			delete(s.exports, id)
		}
	}
}

// createExportTable 把主库某表的 DDL 复制到 exp 附加库（保留 WITHOUT ROWID/主键）。
func createExportTable(ctx context.Context, conn *sql.Conn, table string) error {
	var ddl string
	if err := conn.QueryRowContext(ctx,
		`SELECT sql FROM main.sqlite_master WHERE type='table' AND name=?`, table).Scan(&ddl); err != nil {
		return err
	}
	re := regexp.MustCompile(`(?is)^\s*CREATE\s+TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?` + regexp.QuoteMeta(table) + `\s*`)
	ddl = re.ReplaceAllString(ddl, "CREATE TABLE exp."+table+" ")
	_, err := conn.ExecContext(ctx, ddl)
	return err
}

// buildExport 在独立连接上把主库按时间段复制到临时库。
// 用 ATTACH + 单连接，避免连接池把 ATTACH 状态丢到另一条连接上。
func (s *Server) buildExport(job *exportJob) error {
	ctx := context.Background()
	conn, err := s.st.DB().Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS exp`, job.path); err != nil {
		return fmt.Errorf("attach: %w", err)
	}
	defer conn.ExecContext(ctx, `DETACH DATABASE exp`)

	// 复用主库 DDL 建空表（保留 WITHOUT ROWID/主键，导出体积更紧凑；
	// 只建表不建二级索引——导出库仅用于下载/二次导入）。
	tables := []string{"metrics", "points_l0", "points_l1", "points_l2", "meta", "access_hourly"}
	for _, t := range tables {
		if err := createExportTable(ctx, conn, t); err != nil {
			return fmt.Errorf("schema_%s: %w", t, err)
		}
	}
	var hasAlerts int
	conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.sqlite_master WHERE type='table' AND name='alerts'`).Scan(&hasAlerts)
	if hasAlerts > 0 {
		if err := createExportTable(ctx, conn, "alerts"); err != nil {
			return fmt.Errorf("schema_alerts: %w", err)
		}
	}

	// 预估总行数（进度条分母）。points 带 t 过滤会扫全表，但只 3 次。
	var total int64
	for _, t := range []string{"points_l0", "points_l1", "points_l2"} {
		var n int64
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.`+t+` WHERE t>=? AND t<=?`, job.start, job.end).Scan(&n); err != nil {
			return fmt.Errorf("count_%s: %w", t, err)
		}
		total += n
	}
	{
		var n int64
		conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.access_hourly WHERE hour>=? AND hour<=?`, job.start, job.end).Scan(&n)
		total += n
		if hasAlerts > 0 {
			conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM main.alerts WHERE started>=? AND started<=?`, job.start, job.end).Scan(&n)
			total += n
		}
	}
	if total > exportMaxRows {
		return fmt.Errorf("too_large: %d rows (limit %d)", total, exportMaxRows)
	}
	s.exportUpdate(job.id, func(j *exportJob) { j.total = total; j.stage = "metrics" })

	// 字典与配置全量（与旧版 VACUUM 导出保持一致）。
	if _, err := conn.ExecContext(ctx, `INSERT INTO exp.metrics SELECT * FROM main.metrics`); err != nil {
		return fmt.Errorf("copy_metrics: %w", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO exp.meta SELECT * FROM main.meta`); err != nil {
		return fmt.Errorf("copy_meta: %w", err)
	}

	// 指标 id 列表：points 主键是 (k,t)，按 k 复制才能用上索引；
	// 一次一个指标（每个指标一次 INSERT），进度按指标推进。
	var kids []int64
	rows, err := conn.QueryContext(ctx, `SELECT id FROM main.metrics ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var k int64
		if rows.Scan(&k) == nil {
			kids = append(kids, k)
		}
	}
	rows.Close()

	for _, t := range []string{"points_l0", "points_l1", "points_l2"} {
		s.exportUpdate(job.id, func(j *exportJob) { j.stage = t })
		for _, k := range kids {
			res, err := conn.ExecContext(ctx,
				`INSERT INTO exp.`+t+` SELECT * FROM main.`+t+` WHERE k=? AND t>=? AND t<=?`, k, job.start, job.end)
			if err != nil {
				return fmt.Errorf("copy_%s: %w", t, err)
			}
			n, _ := res.RowsAffected()
			s.exportUpdate(job.id, func(j *exportJob) {
				j.done += n
				j.bytes = fileSize(j.path)
			})
		}
	}

	s.exportUpdate(job.id, func(j *exportJob) { j.stage = "access" })
	if res, err := conn.ExecContext(ctx,
		`INSERT INTO exp.access_hourly SELECT * FROM main.access_hourly WHERE hour>=? AND hour<=?`, job.start, job.end); err != nil {
		return fmt.Errorf("copy_access: %w", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		s.exportUpdate(job.id, func(j *exportJob) { j.done += n; j.bytes = fileSize(j.path) })
	}

	if hasAlerts > 0 {
		s.exportUpdate(job.id, func(j *exportJob) { j.stage = "alerts" })
		if res, err := conn.ExecContext(ctx,
			`INSERT INTO exp.alerts SELECT * FROM main.alerts WHERE started>=? AND started<=?`, job.start, job.end); err != nil {
			return fmt.Errorf("copy_alerts: %w", err)
		} else if n, _ := res.RowsAffected(); n > 0 {
			s.exportUpdate(job.id, func(j *exportJob) { j.done += n; j.bytes = fileSize(j.path) })
		}
	}

	if _, err := conn.ExecContext(ctx, `DETACH DATABASE exp`); err != nil {
		return fmt.Errorf("detach: %w", err)
	}
	// 回滚日志残留清理（正常 DETACH 后已删除，容错）。
	os.Remove(job.path + "-journal")
	os.Remove(job.path + "-wal")
	os.Remove(job.path + "-shm")
	os.Chmod(job.path, 0o600)
	sz := fileSize(job.path)
	if sz <= 0 {
		os.Remove(job.path)
		return fmt.Errorf("export_empty")
	}
	if sz > exportMaxBytes {
		os.Remove(job.path)
		return fmt.Errorf("too_large: %d bytes", sz)
	}
	s.exportUpdate(job.id, func(j *exportJob) {
		j.status = "done"
		j.stage = "done"
		j.bytes = sz
		if j.done < j.total {
			// RowsAffected 与预估值可能因过滤边界略有差异，完成后以实际为准。
			j.done = j.total
		}
	})
	return nil
}

// historyExportStatus GET ?id= ：轮询任务状态。
func (s *Server) historyExportStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method"}`, http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	s.exportMu.Lock()
	j := s.exports[id]
	var out map[string]any
	if j != nil {
		out = map[string]any{
			"id": j.id, "status": j.status, "stage": j.stage,
			"done": j.done, "total": j.total, "bytes": j.bytes,
			"start": j.start, "end": j.end, "error": j.err,
		}
	}
	s.exportMu.Unlock()
	if out == nil {
		http.Error(w, `{"error":"not_found"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, out)
}

// historyExportDownload GET ?id= ：原生下载已完成的任务（不压缩，带 Content-Length）。
func (s *Server) historyExportDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, `{"error":"method"}`, http.StatusMethodNotAllowed)
		return
	}
	id := r.URL.Query().Get("id")
	s.exportMu.Lock()
	j := s.exports[id]
	var path string
	var size int64
	var end int64
	if j != nil && j.status == "done" {
		path, size, end = j.path, j.bytes, j.end
	}
	s.exportMu.Unlock()
	if j == nil {
		http.Error(w, `{"error":"not_found"}`, http.StatusNotFound)
		return
	}
	if path == "" {
		http.Error(w, `{"error":"not_ready"}`, http.StatusConflict)
		return
	}
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, `{"error":"open_failed"}`, http.StatusInternalServerError)
		return
	}
	defer f.Close()
	name := "guanlan-history-" + time.Unix(end, 0).Format("2006-01-02") + ".db"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if _, err := io.Copy(w, f); err != nil {
		return
	}
	// 下载结束即清理（单次下载语义；断点续传不支持，中断后重新生成）。
	s.exportMu.Lock()
	if cur := s.exports[id]; cur != nil && cur.path == path {
		os.Remove(cur.path)
		delete(s.exports, id)
	}
	s.exportMu.Unlock()
}

// historyImport POST（body = 导出的 db 文件字节）：校验与当前库序列集合一致
// （"配置完全一样的机器"），一致则把三层时序数据合并进当前库。
// ?dryRun=1 只做校验与统计、不写库（前端用于先给用户预览确认，防误导入）。
func (s *Server) historyImport(w http.ResponseWriter, r *http.Request) {
	dryRun := r.URL.Query().Get("dryRun") == "1"
	if r.Method != http.MethodPost {
		http.Error(w, `{"error":"method"}`, http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("X-Requested-With") != "guanlan" {
		http.Error(w, `{"error":"csrf"}`, http.StatusForbidden)
		return
	}
	dir := filepath.Dir(s.opt.DbPath)
	tmp := filepath.Join(dir, "guanlan-import.tmp.db")
	defer os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		http.Error(w, `{"error":"tmp_failed"}`, http.StatusInternalServerError)
		return
	}
	// 上限 1GB（30 天×细粒度历史 + 冗余）
	if _, err := io.Copy(out, io.LimitReader(r.Body, 1<<30)); err != nil {
		out.Close()
		http.Error(w, `{"error":"read_failed"}`, http.StatusBadRequest)
		return
	}
	out.Close()

	db := s.st.DB()
	// 只读挂载校验：必须是本应用导出的库，且序列集合与当前库一致（同配置机器）
	if _, err := db.Exec(`ATTACH DATABASE ? AS src_import`, tmp); err != nil {
		http.Error(w, `{"error":"not_a_database"}`, http.StatusBadRequest)
		return
	}
	bad := func(code string, status int) {
		db.Exec(`DETACH DATABASE src_import`)
		http.Error(w, `{"error":"`+code+`"}`, status)
	}
	var cnt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM src_import.sqlite_master
		WHERE type='table' AND name IN ('metrics','points_l0','points_l1','points_l2')`).Scan(&cnt); err != nil || cnt != 4 {
		bad("not_guanlan_backup", http.StatusBadRequest)
		return
	}
	// 文件里出现的序列必须都是当前库认识的（防止导入别的应用/被篡改的库）；
	// 反过来允许当前库多出序列——升级后新增指标（如 power_w）不会让旧备份失效。
	var onlySrc int
	if err := db.QueryRow(`SELECT COUNT(*) FROM src_import.metrics
		WHERE name NOT IN (SELECT name FROM main.metrics)`).Scan(&onlySrc); err != nil {
		bad("verify_failed", http.StatusBadRequest)
		return
	}
	if onlySrc > 0 {
		bad("metrics_mismatch", http.StatusUnprocessableEntity)
		return
	}

	// 统计源库三层行数（dryRun 返回给前端做导入前预览）
	var l0n, l1n, l2n int64
	db.QueryRow(`SELECT COUNT(*) FROM src_import.points_l0`).Scan(&l0n)
	db.QueryRow(`SELECT COUNT(*) FROM src_import.points_l1`).Scan(&l1n)
	db.QueryRow(`SELECT COUNT(*) FROM src_import.points_l2`).Scan(&l2n)
	if dryRun {
		db.Exec(`DETACH DATABASE src_import`)
		writeJSON(w, map[string]any{
			"ok": true, "l0": l0n, "l1": l1n, "l2": l2n, "total": l0n + l1n + l2n,
		})
		return
	}

	// 合并三层时序（按主键幂等覆盖），不动当前配置（meta）
	for _, t := range []string{"points_l0", "points_l1", "points_l2"} {
		if _, err := db.Exec(`INSERT OR REPLACE INTO main.` + t + `
			SELECT s.t, m.id, s.v FROM src_import.` + t + ` s
			JOIN main.metrics m ON m.name = (SELECT name FROM src_import.metrics WHERE id = s.k)`); err != nil {
			bad("merge_failed", http.StatusInternalServerError)
			return
		}
	}
	db.Exec(`DETACH DATABASE src_import`)
	// 降采样游标失效：清零后按保留窗口重新聚合
	s.st.SetMeta("ds_l1_pos", "0")
	s.st.SetMeta("ds_l2_pos", "0")

	var rows int64
	db.QueryRow(`SELECT (SELECT COUNT(*) FROM points_l0) + (SELECT COUNT(*) FROM points_l1) + (SELECT COUNT(*) FROM points_l2)`).Scan(&rows)
	writeJSON(w, map[string]any{"imported": true, "totalRows": rows})
}
