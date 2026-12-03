package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"guanlan/server/internal/collect"
	"guanlan/server/internal/store"
)

// newExportServer 构造带真实 SQLite 的测试服务，便于直接 INSERT 时序数据。
func newExportServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	col := collect.NewCollector(16)
	col.Start(0)
	h := New(col, st, Options{
		Dev:       false,
		Version:   "test",
		DbPath:    dir + "/t.db",
		SetConfig: func(intervalMs, dbMs int64) error { return nil },
	})
	return h, st
}

func TestHistoryExportRangeAndNativeDownload(t *testing.T) {
	h, st := newExportServer(t)
	now := time.Now().Unix()
	db := st.DB()
	if _, err := db.Exec(`INSERT INTO metrics(name) VALUES('cpu')`); err != nil {
		t.Fatal(err)
	}
	var k int64
	db.QueryRow(`SELECT id FROM metrics WHERE name='cpu'`).Scan(&k)
	for _, ts := range []int64{now - 10*86400, now - 3600, now} {
		if _, err := db.Exec(`INSERT INTO points_l0(t,k,v) VALUES(?,?,?)`, ts, k, 1.5); err != nil {
			t.Fatal(err)
		}
	}

	admin := map[string]string{"X-Trim-Isadmin": "true", "X-Requested-With": "guanlan", "Content-Type": "application/json"}

	// 缺防跨站头：403
	if w := post(h, "/api/history/export", `{}`, map[string]string{"X-Trim-Isadmin": "true", "Content-Type": "application/json"}); w.Code != 403 {
		t.Fatalf("缺 CSRF 头 = %d, want 403", w.Code)
	}
	// 时间范围非法：400
	if w := post(h, "/api/history/export", `{"start":200,"end":100}`,
		admin); w.Code != 400 {
		t.Fatalf("非法范围 = %d, want 400", w.Code)
	}

	// 创建任务：只导出最近 2 小时（应排除 10 天前的点）
	w := post(h, "/api/history/export", `{"start":`+itoa(now-7200)+`,"end":`+itoa(now)+`}`, admin)
	if w.Code != 200 {
		t.Fatalf("创建导出任务 = %d (%s)", w.Code, w.Body.String())
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("任务 id 解析失败: %v %s", err, w.Body.String())
	}

	// 轮询直到完成（小数据应毫秒级完成）
	var status struct {
		Status string `json:"status"`
		Done   int64  `json:"done"`
		Total  int64  `json:"total"`
		Error  string `json:"error"`
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		sw := get(h, "/api/history/export/status?id="+created.ID, admin)
		if sw.Code != 200 {
			t.Fatalf("status = %d (%s)", sw.Code, sw.Body.String())
		}
		if err := json.Unmarshal(sw.Body.Bytes(), &status); err != nil {
			t.Fatal(err)
		}
		if status.Status == "done" || status.Status == "error" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status.Status != "done" {
		t.Fatalf("导出未完成: %+v", status)
	}
	if status.Done != 2 || status.Total != 2 {
		t.Fatalf("导出行数 done=%d total=%d, want 2/2", status.Done, status.Total)
	}

	// 原生下载：带 Accept-Encoding: gzip 也必须不压缩，且 Content-Length 正确
	dw := get(h, "/api/history/export/download?id="+created.ID, map[string]string{
		"X-Trim-Isadmin": "true", "Accept-Encoding": "gzip",
	})
	if dw.Code != 200 {
		t.Fatalf("download = %d (%s)", dw.Code, dw.Body.String())
	}
	if enc := dw.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("下载不应压缩, Content-Encoding=%q", enc)
	}
	if cd := dw.Header().Get("Content-Disposition"); !strings.Contains(cd, "guanlan-history-") || !strings.Contains(cd, ".db") {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	if dw.Header().Get("Content-Length") == "" || dw.Header().Get("Content-Length") != itoa(int64(dw.Body.Len())) {
		t.Fatalf("Content-Length=%q, body=%d", dw.Header().Get("Content-Length"), dw.Body.Len())
	}

	// 打开下载文件校验时间段裁剪
	out := filepath.Join(t.TempDir(), "out.db")
	if err := os.WriteFile(out, dw.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	edb, err := sql.Open("sqlite", out)
	if err != nil {
		t.Fatal(err)
	}
	defer edb.Close()
	var n, old int
	edb.QueryRow(`SELECT COUNT(*) FROM points_l0`).Scan(&n)
	edb.QueryRow(`SELECT COUNT(*) FROM points_l0 WHERE t < ?`, now-7200).Scan(&old)
	if n != 2 || old != 0 {
		t.Fatalf("导出库 points_l0 n=%d old=%d, want 2/0", n, old)
	}
	var metrics int
	edb.QueryRow(`SELECT COUNT(*) FROM metrics`).Scan(&metrics)
	if metrics != 1 {
		t.Fatalf("导出库 metrics=%d, want 1（字典应全量复制）", metrics)
	}

	// 下载后任务与临时文件被清理
	if w := get(h, "/api/history/export/status?id="+created.ID, admin); w.Code != 404 {
		t.Fatalf("下载后 status = %d, want 404", w.Code)
	}
}

func TestHistoryExportStatusNotFound(t *testing.T) {
	h, _ := newExportServer(t)
	if w := get(h, "/api/history/export/status?id=nope",
		map[string]string{"X-Trim-Isadmin": "true"}); w.Code != 404 {
		t.Fatalf("未知任务 = %d, want 404", w.Code)
	}
	if w := get(h, "/api/history/export/download?id=nope",
		map[string]string{"X-Trim-Isadmin": "true"}); w.Code != 404 {
		t.Fatalf("未知下载 = %d, want 404", w.Code)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
