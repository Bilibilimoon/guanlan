package api

import (
	"encoding/json"
	"io"
	"net/http"
)

// tcpEnabled 读取 meta tcp_enabled（"1"/"0"），缺省视为开启。
func (s *Server) tcpEnabled() bool {
	v, ok := s.st.GetMeta("tcp_enabled")
	if !ok {
		return true
	}
	return v != "0"
}

// netGet GET /api/net（gateRO）：返回局域网直连监听状态。
// restartRequired 恒为 false：GET 只读，不涉及重启。
func (s *Server) netGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"tcpEnabled":      s.tcpEnabled(),
		"tcpPort":         s.opt.TCPPort,
		"restartRequired": false,
	})
}

// netPost POST /api/net（gate）：修改直连开关并写 meta tcp_enabled，
// 实际监听状态需重启应用后生效，故返回 restartRequired=true。
// 防跨站：要求自定义头 X-Requested-With: guanlan。
func (s *Server) netPost(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Requested-With") != "guanlan" {
		http.Error(w, `{"error":"csrf"}`, http.StatusForbidden)
		return
	}
	var req struct {
		TCPEnabled *bool `json:"tcpEnabled"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req); err != nil || req.TCPEnabled == nil {
		http.Error(w, `{"error":"bad_json"}`, http.StatusBadRequest)
		return
	}
	v := "0"
	if *req.TCPEnabled {
		v = "1"
	}
	if err := s.st.SetMeta("tcp_enabled", v); err != nil {
		http.Error(w, `{"error":"save_failed"}`, http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"tcpEnabled":      *req.TCPEnabled,
		"tcpPort":         s.opt.TCPPort,
		"restartRequired": true,
	})
}
