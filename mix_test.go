package main

import (
	"errors"
	"testing"
)

func TestMixConfigFromEnv(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "true": true, "ON": true, "0": false, "": false, "no": false} {
		got := mixConfigFromEnv(func(string) string { return v })
		if got != want {
			t.Errorf("MIX=%q: got %v want %v", v, got, want)
		}
	}
}

func TestBuyRoutePOV(t *testing.T) {
	cases := []struct {
		pov, mix, dip, disloc, want bool
	}{
		{false, false, false, false, false}, // lama: semua maker
		{false, true, false, false, false},  // MIX tanpa POV: maker
		{true, false, false, false, true},   // lama: semua POV
		{true, false, true, false, true},
		{true, false, false, true, true},
		{true, true, false, false, true}, // MIX normal: POV
		{true, true, true, false, false}, // MIX dip: maker
		{true, true, false, true, false}, // MIX dislokasi: maker
	}
	for _, c := range cases {
		if got := buyRoutePOV(c.pov, c.mix, c.dip, c.disloc); got != c.want {
			t.Errorf("buyRoutePOV(pov=%v mix=%v dip=%v disloc=%v)=%v want %v",
				c.pov, c.mix, c.dip, c.disloc, got, c.want)
		}
	}
}

func TestPOVFallbackToMaker(t *testing.T) {
	err := errors.New("POV berakhir tanpa isi")
	if !povFallbackToMaker(true, true, "", err) {
		t.Error("POV kosong + MIX: harus fallback")
	}
	if povFallbackToMaker(true, true, "1.5", err) {
		t.Error("isi parsial tidak boleh ditambah")
	}
	if povFallbackToMaker(false, true, "", err) {
		t.Error("MIX mati: tidak ada fallback")
	}
	if povFallbackToMaker(true, true, "", nil) {
		t.Error("tanpa error: tidak ada fallback")
	}
}
