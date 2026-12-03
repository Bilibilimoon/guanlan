package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"guanlan/server/internal/collect"
	"guanlan/server/internal/store"
)

// newNetTestServer 构造可访问底层 store 的测试服务器（直连端口 9780）。
func newNetTestServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/t.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	col := collect.NewCollector(16)
	col.Start(0)
	h := New(col, st, Options{
		Dev:        false,
		Version:    "test",
		DbPath:     t.TempDir() + "/t.db",
		TCPPort:    9780,
		TCPEnabled: true,
		SetConfig:  func(intervalMs, dbMs int64) error { return nil },
	})
	return h, st
}

func decodeJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("JSON 解析失败: %v（body=%q）", err, w.Body.String())
	}
	return out
}

// TestNetGet 覆盖 GET /api/net：管理员放行、缺省开启、meta 可关闭。
func TestNetGet(t *testing.T) {
	h, st := newNetTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true"}

	// 非管理员：403
	if w := get(h, "/api/net", nil); w.Code != http.StatusForbidden {
		t.Fatalf("无管理员 = %d, want 403", w.Code)
	}

	// 未写 meta：tcpEnabled 缺省 true，tcpPort 取 Options，无需重启
	w := get(h, "/api/net", admin)
	if w.Code != http.StatusOK {
		t.Fatalf("管理员 = %d, want 200", w.Code)
	}
	m := decodeJSON(t, w)
	if m["tcpEnabled"] != true {
		t.Fatalf("缺省 tcpEnabled = %v, want true", m["tcpEnabled"])
	}
	if m["tcpPort"] != float64(9780) {
		t.Fatalf("tcpPort = %v, want 9780", m["tcpPort"])
	}
	if m["restartRequired"] != false {
		t.Fatalf("GET restartRequired = %v, want false", m["restartRequired"])
	}

	// meta 置 "0"：GET 反映关闭
	if err := st.SetMeta("tcp_enabled", "0"); err != nil {
		t.Fatal(err)
	}
	w = get(h, "/api/net", admin)
	if w.Code != http.StatusOK {
		t.Fatalf("meta=0 时 GET = %d, want 200", w.Code)
	}
	if m := decodeJSON(t, w); m["tcpEnabled"] != false {
		t.Fatalf("meta=0 tcpEnabled = %v, want false", m["tcpEnabled"])
	}
}

// TestNetPostCSRFAndPersist 覆盖 POST /api/net：CSRF 头校验、写 meta、重启标记。
func TestNetPostCSRFAndPersist(t *testing.T) {
	h, st := newNetTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true", "Content-Type": "application/json"}

	// 缺 X-Requested-With：403 csrf
	if w := post(h, "/api/net", `{"tcpEnabled":false}`, admin); w.Code != http.StatusForbidden {
		t.Fatalf("无 CSRF 头 = %d, want 403", w.Code)
	}
	// 非管理员（即使带 CSRF 头）：403
	if w := post(h, "/api/net", `{"tcpEnabled":false}`,
		map[string]string{"X-Requested-With": "guanlan", "Content-Type": "application/json"}); w.Code != http.StatusForbidden {
		t.Fatalf("非管理员 = %d, want 403", w.Code)
	}
	// 合法关闭：200、meta 写 "0"、restartRequired=true
	admin["X-Requested-With"] = "guanlan"
	w := post(h, "/api/net", `{"tcpEnabled":false}`, admin)
	if w.Code != http.StatusOK {
		t.Fatalf("合法关闭 = %d, want 200（body=%q）", w.Code, w.Body.String())
	}
	m := decodeJSON(t, w)
	if m["tcpEnabled"] != false {
		t.Fatalf("返回 tcpEnabled = %v, want false", m["tcpEnabled"])
	}
	if m["tcpPort"] != float64(9780) {
		t.Fatalf("返回 tcpPort = %v, want 9780", m["tcpPort"])
	}
	if m["restartRequired"] != true {
		t.Fatalf("POST restartRequired = %v, want true", m["restartRequired"])
	}
	if v, _ := st.GetMeta("tcp_enabled"); v != "0" {
		t.Fatalf("meta tcp_enabled = %q, want \"0\"", v)
	}

	// 再次开启：meta 写 "1"，GET 反映开启
	if w := post(h, "/api/net", `{"tcpEnabled":true}`, admin); w.Code != http.StatusOK {
		t.Fatalf("合法开启 = %d, want 200", w.Code)
	}
	if v, _ := st.GetMeta("tcp_enabled"); v != "1" {
		t.Fatalf("meta tcp_enabled = %q, want \"1\"", v)
	}
	if m := decodeJSON(t, get(h, "/api/net", map[string]string{"X-Trim-Isadmin": "true"})); m["tcpEnabled"] != true {
		t.Fatalf("开启后 GET tcpEnabled = %v, want true", m["tcpEnabled"])
	}

	// body 缺 tcpEnabled：400
	if w := post(h, "/api/net", `{}`, admin); w.Code != http.StatusBadRequest {
		t.Fatalf("缺字段 = %d, want 400", w.Code)
	}
}

// TestConfigTCPUnits 校验 config GET/export/import 与直连开关字段的契约。
func TestConfigTCPUnits(t *testing.T) {
	h, st := newNetTestServer(t)
	admin := map[string]string{"X-Trim-Isadmin": "true", "Content-Type": "application/json"}

	// config GET 带 tcpEnabled / tcpPort
	m := decodeJSON(t, get(h, "/api/config", admin))
	if m["tcpEnabled"] != true || m["tcpPort"] != float64(9780) {
		t.Fatalf("config GET tcp 字段 = %v/%v, want true/9780", m["tcpEnabled"], m["tcpPort"])
	}

	// export 带 tcpEnabled
	m = decodeJSON(t, get(h, "/api/config/export", admin))
	if m["tcpEnabled"] != true {
		t.Fatalf("export tcpEnabled = %v, want true", m["tcpEnabled"])
	}

	// import 接受 tcpEnabled 并写 meta
	m = decodeJSON(t, post(h, "/api/config/import", `{"app":"guanlan","tcpEnabled":false}`,
		map[string]string{"X-Trim-Isadmin": "true", "X-Requested-With": "guanlan", "Content-Type": "application/json"}))
	found := false
	if applied, ok := m["applied"].([]any); ok {
		for _, v := range applied {
			if v == "tcpEnabled" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("import applied 未含 tcpEnabled: %v", m["applied"])
	}
	if v, _ := st.GetMeta("tcp_enabled"); v != "0" {
		t.Fatalf("import 后 meta tcp_enabled = %q, want \"0\"", v)
	}
}

// TestSecurityHeadersCSP 校验 CSP 响应头。
func TestSecurityHeadersCSP(t *testing.T) {
	h := newTestServer(t)
	w := get(h, "/api/healthz", nil)
	const want = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'self'"
	if got := w.Header().Get("Content-Security-Policy"); got != want {
		t.Fatalf("CSP = %q, want %q", got, want)
	}
}
