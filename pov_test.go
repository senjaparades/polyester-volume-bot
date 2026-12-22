package main

import "testing"

func TestPOVConfigFromEnv(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want povConfig
	}{
		{"default mati", map[string]string{}, povConfig{Enabled: false, RateBps: 1000, DurationMs: 300000}},
		{"POV=1", map[string]string{"POV": "1"}, povConfig{Enabled: true, RateBps: 1000, DurationMs: 300000}},
		{"alias POV_BUY=1", map[string]string{"POV_BUY": "1"}, povConfig{Enabled: true, RateBps: 1000, DurationMs: 300000}},
		{"POV=0 tetap mati", map[string]string{"POV": "0"}, povConfig{Enabled: false, RateBps: 1000, DurationMs: 300000}},
		{"rate dan durasi khusus", map[string]string{"POV": "on", "POV_RATE_BPS": "2500", "POV_DURATION_MS": "900000"}, povConfig{Enabled: true, RateBps: 2500, DurationMs: 900000}},
		{"rate di bawah batas dijepit", map[string]string{"POV_RATE_BPS": "10"}, povConfig{Enabled: false, RateBps: 100, DurationMs: 300000}},
		{"rate di atas batas dijepit", map[string]string{"POV_RATE_BPS": "9999"}, povConfig{Enabled: false, RateBps: 5000, DurationMs: 300000}},
		{"durasi di bawah batas dijepit", map[string]string{"POV_DURATION_MS": "1000"}, povConfig{Enabled: false, RateBps: 1000, DurationMs: 60000}},
		{"durasi di atas batas dijepit", map[string]string{"POV_DURATION_MS": "999999999"}, povConfig{Enabled: false, RateBps: 1000, DurationMs: 86400000}},
		{"nilai rusak jatuh ke default", map[string]string{"POV_RATE_BPS": "abc", "POV_DURATION_MS": "xyz"}, povConfig{Enabled: false, RateBps: 1000, DurationMs: 300000}},
	}
	for _, tc := range cases {
		got := povConfigFromEnv(func(k string) string { return tc.env[k] })
		if got != tc.want {
			t.Errorf("%s: povConfigFromEnv() = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestParsePOVCreateResponse(t *testing.T) {
	// Bentuk respons asli uji live 2026-12-21 (cmd/povtest).
	body := []byte(`{"acceptedAt":"2026-12-20T20:45:13.380772951Z","acceptedAtTsNs":"1797799513380772951","clientTriggerId":"povtest-1797799512","triggerId":"trg_VBMUMv9V48C"}`)
	id, err := parsePOVCreateResponse(body)
	if err != nil || id != "trg_VBMUMv9V48C" {
		t.Errorf("parsePOVCreateResponse() = %q, %v", id, err)
	}
	if _, err := parsePOVCreateResponse([]byte(`{"code":"POV_RATE_INVALID"}`)); err == nil {
		t.Error("respons tanpa triggerId harus error")
	}
	if _, err := parsePOVCreateResponse([]byte(`bukan json`)); err == nil {
		t.Error("json rusak harus error")
	}
}

func TestParsePOVGetResponse(t *testing.T) {
	// Bentuk respons asli uji live 2026-12-21: COMPLETED, 2 slice, isi penuh.
	body := []byte(`{"trigger":{"clientTriggerId":"povtest-1797799512","qty":"1","symbol":"SOL-USDT","triggerId":"trg_VBMUMv9V48C","status":"COMPLETED","pov":{"durationMs":300000,"limitPrice":"61","participationRateBps":1000,"side":"BUY"},"povState":{"beyondLimit":false,"eligibleVolume":"38.360818","executedQty":"1","expiresAt":"2026-12-20T20:50:13.380772951Z","slicesPlaced":2}}}`)
	st, err := parsePOVGetResponse(body)
	if err != nil {
		t.Fatalf("parsePOVGetResponse(): %v", err)
	}
	if st.Status != "COMPLETED" || st.POVState.ExecutedQty != "1" || st.POVState.SlicesPlaced != 2 || st.POVState.EligibleVolume != "38.360818" {
		t.Errorf("status terbaca salah: %+v", st)
	}
	if !povTerminal(st.Status) {
		t.Error("COMPLETED harus terminal")
	}
	for _, s := range []string{"RUNNING", "CREATED", "ARMED", ""} {
		if povTerminal(s) {
			t.Errorf("%q tidak boleh terminal", s)
		}
	}
	for _, s := range []string{"CANCELED", "FAILED"} {
		if !povTerminal(s) {
			t.Errorf("%q harus terminal", s)
		}
	}
	if _, err := parsePOVGetResponse([]byte(`{"trigger":{}}`)); err == nil {
		t.Error("respons tanpa status harus error")
	}
}

func TestPOVForbiddenPair(t *testing.T) {
	for _, s := range []string{"USDC-USDT"} {
		if !povForbiddenPair(s) {
			t.Errorf("%s harus terlarang", s)
		}
	}
	for _, s := range []string{"BTC-USDT", "ETH-USDT", "eth-usdt", "SOL-USDT", "DOGE-USDT", "XAUT-USDT"} {
		if povForbiddenPair(s) {
			t.Errorf("%s tidak boleh terlarang", s)
		}
	}
}

func TestPOVLimitPrice(t *testing.T) {
	cases := []struct{ px, tick, want string }{
		{"60.37", "0.01", "60.37"},
		{"60.371", "0.01", "60.38"},
		{"0.04952", "0.00001", "0.04952"},
		{"61", "", "61"},
		{"abc", "0.01", ""},
		{"0", "0.01", ""},
	}
	for _, tc := range cases {
		if got := povLimitPrice(tc.px, tc.tick); got != tc.want {
			t.Errorf("povLimitPrice(%q,%q) = %q, want %q", tc.px, tc.tick, got, tc.want)
		}
	}
}

func TestFloorQtyToStepStr(t *testing.T) {
	cases := []struct {
		qty      float64
		step     string
		fallback int
		want     string
	}{
		{34257567.905846, "1", 6, "34257567"}, // BONK 0 desimal
		{85.72378, "0.1", 6, "85.7"},
		{6.403245, "0.000001", 6, "6.403245"},
		{1.9999, "0.01", 6, "1.99"},
		{5.5, "", 2, "5.50"},
		{5.5, "abc", 0, "5"},
	}
	for _, tc := range cases {
		if got := floorQtyToStepStr(tc.qty, tc.step, tc.fallback); got != tc.want {
			t.Errorf("floorQtyToStepStr(%v,%q,%d) = %q, want %q", tc.qty, tc.step, tc.fallback, got, tc.want)
		}
	}
}
