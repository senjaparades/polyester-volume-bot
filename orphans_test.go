package main

import (
	"testing"
	"time"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// placementTimeOrphan harus membaca umur dari kedua format ClientOrderID:
// slot-sell-<unixnano>-<seq> dan slm-<unixnano> (jual pasar stop-loss).
// Regresi: slm- dulu mengembalikan false sehingga sweep tidak pernah
// membersihkan sell pasar stop-loss yang nyangkut (XRP 2026-12-05).
func TestPlacementTimeOrphan(t *testing.T) {
	now := time.Now()
	ns := now.UnixNano()

	cases := []struct {
		cid string
		ok  bool
	}{
		{"slot-sell-1796425278548944178-47", true},
		{"slm-1796424483037998797", true},
		{"slm-abc", false},
		{"", false},
		{"slot-sell-abc-47", false},
	}
	for _, tc := range cases {
		_, ok := placementTimeOrphan(tc.cid)
		if ok != tc.ok {
			t.Fatalf("placementTimeOrphan(%q) ok=%v, mau %v", tc.cid, ok, tc.ok)
		}
	}
	// Umur slm- harus terbaca dengan benar (bukan nol).
	pt, _ := placementTimeOrphan("slm-1796424483037998797")
	want := time.Unix(0, 1796424483037998797)
	if !pt.Equal(want) {
		t.Fatalf("placementTimeOrphan slm-: dapat %v, mau %v", pt, want)
	}
	_ = ns
}

// sellableBalance harus memakai Available, bukan Trading total.
// Regresi 2026-12-14: reward klaim USDC trading=100 reserved=100
// available=0 dijual ulang tiap 60 detik dan selalu "Insufficient
// funds" (152x/15 menit). Available kosong -> fallback Trading.
func TestSellableBalance(t *testing.T) {
	cases := []struct {
		name string
		b    models.AssetBalance
		want float64
	}{
		{"terkunci penuh", models.AssetBalance{Trading: "100000000000000000000", Reserved: "100000000000000000000", Available: "0"}, 0},
		{"bebas sebagian", models.AssetBalance{Trading: "100000000000000000000", Reserved: "40000000000000000000", Available: "60000000000000000000"}, 60},
		{"available kosong fallback trading", models.AssetBalance{Trading: "2500000000000000000"}, 2.5},
	}
	for _, tc := range cases {
		got, err := sellableBalance(tc.b)
		if err != nil {
			t.Fatalf("%s: err %v", tc.name, err)
		}
		if got != tc.want {
			t.Fatalf("%s: dapat %v, mau %v", tc.name, got, tc.want)
		}
	}
}

// relistVerdictFor: pair dipegang slot TANPA order jual harus dicatat
// yatim (relistAbortHeld), bukan dihapus. Regresi 2026-12-19: BNB
// 2,434937 (~$1.109) buy terisi saat VM diganti; tiap relist batal
// karena slot screening sesaat mengklaim BNB tepat pada cek ulang,
// catatan yatim dihapus, screening mengklaim lagi, posisi tanpa
// sell/stop-loss berulang tiap menit.
func TestRelistVerdictFor(t *testing.T) {
	cases := []struct {
		held, openSell bool
		want           relistVerdict
	}{
		{false, false, relistProceed},
		{true, false, relistAbortHeld},
		{false, true, relistAbortManaged},
		{true, true, relistAbortManaged},
	}
	for _, tc := range cases {
		if got := relistVerdictFor(tc.held, tc.openSell); got != tc.want {
			t.Fatalf("relistVerdictFor(held=%v, openSell=%v)=%v, mau %v", tc.held, tc.openSell, got, tc.want)
		}
	}
}
