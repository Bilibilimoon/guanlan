package alert

import (
	"testing"

	"guanlan/server/internal/collect"
)

func TestMetricValue(t *testing.T) {
	sm := collect.Sample{
		Temps: map[string]float64{
			"package-thermal": 50, "gpu-thermal": 60, "npu-thermal": 45, "sda": 40,
		},
		MemTotal: 1000, MemUsed: 920,
		Mounts: []collect.Mount{{Dir: "/", Total: 100, Free: 2}},
		Fan:    1400, Load1: 3,
	}
	cases := []struct {
		metric string
		want   float64
		ok     bool
	}{
		{"temp.any", 60, true},  // SoC 各路最大（不含盘温）
		{"temp.disk", 40, true}, // 盘温最大（不含 SoC）
		{"mem_pct", 92, true},
		{"fs", 98, true},
		{"fan", 1400, true},
		{"load1", 3, true},
		{"nope", 0, false},
	}
	for _, c := range cases {
		got, ok := metricValue(c.metric, sm)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%s = (%v,%v), want (%v,%v)", c.metric, got, ok, c.want, c.ok)
		}
	}
}

func TestBreach(t *testing.T) {
	r := Rule{Op: ">", Threshold: 90}
	if !breach(r, 91) || breach(r, 90) {
		t.Fatal("> 判断错误（应严格大于）")
	}
	r2 := Rule{Op: "<", Threshold: 500}
	if !breach(r2, 400) || breach(r2, 500) {
		t.Fatal("< 判断错误（应严格小于）")
	}
}

func TestDefaultRulesSanity(t *testing.T) {
	ids := map[string]bool{}
	for _, r := range DefaultRules() {
		if ids[r.ID] {
			t.Fatalf("规则 ID 重复: %s", r.ID)
		}
		ids[r.ID] = true
		if r.Op != ">" && r.Op != "<" {
			t.Fatalf("%s 非法操作符 %s", r.ID, r.Op)
		}
		if r.ForMin > 15 {
			t.Fatalf("%s ForMin 超过环形缓冲能力(15min): %d", r.ID, r.ForMin)
		}
		if r.Level != "warn" && r.Level != "crit" {
			t.Fatalf("%s 非法级别 %s", r.ID, r.Level)
		}
	}
}

func TestMaxTempSkipsWifiAndOutliers(t *testing.T) {
	sm := collect.Sample{Temps: map[string]float64{
		"package-thermal": 55, "sda": 68, "iwlwifi_1": 127, "wlan0": 130,
	}}
	// 硬盘温度不应把无线网卡哨兵值（127/130）算进去
	if got := maxTemp(sm, false); got != 68 {
		t.Fatalf("maxTemp(disk) = %v, want 68", got)
	}
	// SoC 温度不受影响
	if got := maxTemp(sm, true); got != 55 {
		t.Fatalf("maxTemp(soc) = %v, want 55", got)
	}
	// 只有无线网卡与越界值时不产生有效温度
	sm2 := collect.Sample{Temps: map[string]float64{"iwlwifi_2": 127, "sda": -273}}
	if got := maxTemp(sm2, false); got != -273 {
		t.Fatalf("maxTemp(disk) = %v, want -273（无有效值）", got)
	}
}
