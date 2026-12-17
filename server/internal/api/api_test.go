package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"guanlan/server/internal/collect"
	"guanlan/server/internal/store"
)

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	s, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	col := collect.NewCollector(16)
	col.Start(0) // 不采集（间隔 0 会被夹到最小值；测试只关心鉴权）
	return New(col, s, Options{
		Dev:       false,
		Version:   "test",
		DbPath:    t.TempDir() + "/t.db",
		SetConfig: func(intervalMs, dbMs int64) error { return nil },
	})
}

func get(h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func post(h http.Handler, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestGateAdminOnly(t *testing.T) {
	h := newTestServer(t)
	// 无头：403
	if w := get(h, "/api/realtime", nil); w.Code != 403 {
		t.Fatalf("无头 = %d, want 403", w.Code)
	}
	// 伪造数值 1：仍 403（网关真实值是 true）
	if w := get(h, "/api/realtime", map[string]string{"X-Trim-Isadmin": "1"}); w.Code != 403 {
		t.Fatalf("Isadmin=1 = %d, want 403", w.Code)
	}
	// 管理员 true：放行
	if w := get(h, "/api/realtime", map[string]string{"X-Trim-Isadmin": "true"}); w.Code != 200 {
		t.Fatalf("Isadmin=true = %d, want 200", w.Code)
	}
	// healthz 永远放行
	if w := get(h, "/api/healthz", nil); w.Code != 200 {
		t.Fatalf("healthz = %d, want 200", w.Code)
	}
}

func TestWriteRequiresCSRFHeader(t *testing.T) {
	h := newTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true", "Content-Type": "application/json"}
	// 缺 X-Requested-With：403
	if w := post(h, "/api/config", `{"intervalMs":2000}`, admin); w.Code != 403 {
		t.Fatalf("无 CSRF 头 = %d, want 403", w.Code)
	}
	// 带头但越界：400
	admin["X-Requested-With"] = "guanlan"
	if w := post(h, "/api/config", `{"intervalMs":99999}`, admin); w.Code != 400 {
		t.Fatalf("越界 = %d, want 400", w.Code)
	}
	// 正常：200
	if w := post(h, "/api/config", `{"intervalMs":2000}`, admin); w.Code != 200 {
		t.Fatalf("合法 = %d, want 200", w.Code)
	}
}

func TestTCPReadOnlyChannel(t *testing.T) {
	h := newTestServer(t)
	tcp := MarkTCP(h)
	// TCP GET 只读：放行
	if w := get(tcp, "/api/realtime", nil); w.Code != 200 {
		t.Fatalf("TCP GET = %d, want 200", w.Code)
	}
	// TCP 写：403（即使伪造管理员头也无网关可信链路）
	if w := post(tcp, "/api/config", `{"intervalMs":2000}`,
		map[string]string{"X-Trim-Isadmin": "true", "X-Requested-With": "guanlan", "Content-Type": "application/json"}); w.Code != 403 {
		t.Fatalf("TCP 伪造管理员写 = %d, want 403", w.Code)
	}
	// ctx 标记不可被请求伪造：普通 handler 上同样请求仍 403（对照）
	if w := post(h, "/api/config", `{"intervalMs":2000}`,
		map[string]string{"X-Requested-With": "guanlan", "Content-Type": "application/json"}); w.Code != 403 {
		t.Fatalf("非 TCP 无管理员 = %d, want 403", w.Code)
	}
	_ = context.Background()
}

func TestDataClearRequiresConfirm(t *testing.T) {
	h := newTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true", "X-Requested-With": "guanlan", "Content-Type": "application/json"}
	// 错误确认词：400
	if w := post(h, "/api/data/clear", `{"confirm":"yes"}`, admin); w.Code != 400 {
		t.Fatalf("错误确认词 = %d, want 400", w.Code)
	}
	// 正确确认词：200
	if w := post(h, "/api/data/clear", `{"confirm":"CLEAR"}`, admin); w.Code != 200 {
		t.Fatalf("CLEAR = %d, want 200", w.Code)
	}
}

func TestSeriesLevelWhitelist(t *testing.T) {
	h := newTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true"}
	// 注入尝试：level 白名单回落 l0，不报错不注入
	w := get(h, "/api/series?metrics=cpu&start=1&end=2&level=l2%27%20OR%201=1--", admin)
	if w.Code == 500 {
		t.Fatalf("level 注入导致 500")
	}
	// 空参数：400
	if w := get(h, "/api/series?metrics=&start=0&end=0", admin); w.Code != 400 {
		t.Fatalf("空参数 = %d, want 400", w.Code)
	}
}

func TestDataClearBefore(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	col := collect.NewCollector(16)
	col.Start(0)
	h := New(col, st, Options{
		Version:   "test",
		DbPath:    t.TempDir() + "/t.db",
		SetConfig: func(intervalMs, dbMs int64) error { return nil },
	})
	admin := map[string]string{"X-Trim-Isadmin": "true", "X-Requested-With": "guanlan", "Content-Type": "application/json"}
	now := time.Now().Unix()
	oldT, newT := now-10*86400, now
	cutoff := now - 5*86400
	db := st.DB()
	for _, tb := range []string{"points_l0", "points_l1", "points_l2"} {
		for _, ts := range []int64{oldT, newT} {
			if _, err := db.Exec(`INSERT INTO `+tb+`(t,k,v) VALUES(?,?,?)`, ts, "cpu", 1.0); err != nil {
				t.Fatalf("插入 %s: %v", tb, err)
			}
		}
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS alerts(
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		started INTEGER NOT NULL, resolved INTEGER DEFAULT 0,
		rule_id TEXT NOT NULL, metric TEXT NOT NULL, value REAL, level TEXT, acked INTEGER DEFAULT 0
	)`); err != nil {
		t.Fatal(err)
	}
	for _, ts := range []int64{oldT, newT} {
		if _, err := db.Exec(`INSERT INTO alerts(started,rule_id,metric) VALUES(?,?,?)`, ts, "r", "cpu"); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.SetMeta("ds_l1_pos", "12345"); err != nil {
		t.Fatal(err)
	}
	count := func(q string, args ...any) int64 {
		var n int64
		if err := db.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatalf("count %q: %v", q, err)
		}
		return n
	}
	// 非法 before：负数 / 未来 → 400，且不删数据
	for _, bad := range []int64{-1, now + 3600} {
		if w := post(h, "/api/data/clear", fmt.Sprintf(`{"confirm":"CLEAR","before":%d}`, bad), admin); w.Code != 400 {
			t.Fatalf("before=%d = %d, want 400", bad, w.Code)
		}
	}
	if n := count(`SELECT COUNT(*) FROM points_l0`); n != 2 {
		t.Fatalf("非法请求后 points_l0 = %d, want 2", n)
	}
	// 只删 5 天前的旧数据：旧数据删除、新数据保留、告警同步、游标不重置
	if w := post(h, "/api/data/clear", fmt.Sprintf(`{"confirm":"CLEAR","before":%d}`, cutoff), admin); w.Code != 200 {
		t.Fatalf("按时间段删除 = %d, want 200", w.Code)
	}
	for _, tb := range []string{"points_l0", "points_l1", "points_l2"} {
		if n := count(`SELECT COUNT(*) FROM `+tb+` WHERE t < ?`, cutoff); n != 0 {
			t.Fatalf("%s 旧数据未删除: %d", tb, n)
		}
		if n := count(`SELECT COUNT(*) FROM `+tb+` WHERE t >= ?`, cutoff); n != 1 {
			t.Fatalf("%s 新数据丢失: %d", tb, n)
		}
	}
	if n := count(`SELECT COUNT(*) FROM alerts WHERE started < ?`, cutoff); n != 0 {
		t.Fatalf("旧告警未删除: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM alerts WHERE started >= ?`, cutoff); n != 1 {
		t.Fatalf("新告警丢失: %d", n)
	}
	if v, _ := st.GetMeta("ds_l1_pos"); v != "12345" {
		t.Fatalf("按时间段删除不应重置降采样游标，得到 %q", v)
	}
	// 全部清空（before 缺省）仍归零游标并清空剩余数据
	if w := post(h, "/api/data/clear", `{"confirm":"CLEAR"}`, admin); w.Code != 200 {
		t.Fatalf("全部清空 = %d, want 200", w.Code)
	}
	for _, tb := range []string{"points_l0", "points_l1", "points_l2", "alerts"} {
		if n := count(`SELECT COUNT(*) FROM ` + tb); n != 0 {
			t.Fatalf("%s 全清后残留 %d 行", tb, n)
		}
	}
	if v, _ := st.GetMeta("ds_l1_pos"); v != "0" {
		t.Fatalf("全清后游标 = %q, want 0", v)
	}
}
