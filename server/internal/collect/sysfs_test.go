package collect

import (
	"math"
	"testing"
)

func TestIsWifiTempSensor(t *testing.T) {
	for _, k := range []string{"iwlwifi_1", "wlan0", "wlp2s0", "wifi_0"} {
		if !IsWifiTempSensor(k) {
			t.Errorf("%q 应识别为无线网卡传感器", k)
		}
	}
	for _, k := range []string{"package-thermal", "sda", "nvme0n1", "drivetemp.0"} {
		if IsWifiTempSensor(k) {
			t.Errorf("%q 不应识别为无线网卡传感器", k)
		}
	}
}

func TestValidTemp(t *testing.T) {
	cases := []struct {
		name string
		v    float64
		ok   bool
	}{
		{"package-thermal", 55, true},
		{"package-thermal", 150, true},
		{"package-thermal", 150.1, false},
		{"package-thermal", -40, true},
		{"package-thermal", -40.1, false},
		{"sda", 40, true},
		{"iwlwifi_1", 55, true},
		{"iwlwifi_1", 0, false},
		{"iwlwifi_1", 127, false},
		{"iwlwifi_1", 128, false},
		{"iwlwifi_1", -273, false},
		{"wlp2s0", 125, true},
		{"wlp2s0", 125.1, false},
	}
	for _, c := range cases {
		if got := validTemp(c.name, c.v); got != c.ok {
			t.Errorf("validTemp(%q, %v) = %v, want %v", c.name, c.v, got, c.ok)
		}
	}
	if validTemp("package-thermal", math.NaN()) {
		t.Error("NaN 不应被视为有效温度")
	}
	if validTemp("package-thermal", math.Inf(1)) {
		t.Error("+Inf 不应被视为有效温度")
	}
}
