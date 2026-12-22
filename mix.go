package main

// mix.go: mode MIX (2026-12-21, DWI: "kamu mix aja, gimana baik dan
// lancarnya"), pola sama seperti ICEBERG/OCO/POV — env MIX=1 mengaktifkan,
// default 0. MIX adalah lapisan routing eksekusi di atas mode yang ada,
// bukan strategi baru:
//
//   - Slot NORMAL: beli via POV (slice IOC mengikuti volume, kepastian
//     isi tinggi; historis order limit hanya 34% terisi, 52% batal).
//     Fee taker VIP0 15 bps tertutup floor jual 26 bps (15+10 maker).
//   - Slot DIP-BUY / DISLOKASI: beli maker post-only. Keunggulan mode ini
//     adalah harga (beli di bawah index / saat jatuh); POV dengan limit
//     seketat harga dislokasi hanya terisi bila ask turun ke limit,
//     sedangkan order maker yang beristirahat di book terisi saat penjual
//     datang, plus fee maker 10 bps lebih murah dari taker.
//   - Fallback: POV berakhir tanpa isi sama sekali -> sekali coba maker
//     post-only dengan sisa waktu beli, supaya slot tidak kosong percuma.
//     Isi parsial POV TIDAK ditambah (jual hanya yang terisi, aman).
//   - Jual tetap bertahap post-only + stop-loss manual (terbukti); OCO
//     tetap mati sesuai keputusan DWI, trailing/TWAP/Ladder dievaluasi
//     dan tidak dipakai: ukuran slot ~$385 tidak butuh TWAP, Ladder
//     menambah trigger tak teruji live untuk keunggulan yang sudah
//     dicakup routing dip/dislokasi maker, trailing mengganti stop-loss
//     manual yang sudah terkalibrasi (-50 bps).
//
// MIX mati: perilaku lama persis (POV=1 semua slot POV, POV=0 semua maker).
// Guard ETH/BTC/USDC dan verifyBuyCredit tidak berubah.

import (
	"os"
	"strings"
	"sync/atomic"
)

var mixEnabled atomic.Bool

func setMixEnabled(enabled bool) {
	mixEnabled.Store(enabled)
}

func isMixEnabled() bool {
	return mixEnabled.Load()
}

func mixConfigFromEnv(getenv func(string) string) bool {
	switch strings.ToLower(strings.TrimSpace(getenv("MIX"))) {
	case "1", "true", "yes", "y", "on":
		return true
	}
	return false
}

func loadMixConfig() bool {
	return mixConfigFromEnv(os.Getenv)
}

// buyRoutePOV memutuskan jalur beli satu slot. povOn adalah saklar POV,
// mixOn saklar MIX, isDip/isDisloc mode slot hasil screening.
func buyRoutePOV(povOn, mixOn, isDip, isDisloc bool) bool {
	if !povOn {
		return false
	}
	if mixOn && (isDip || isDisloc) {
		return false // harga adalah keunggulan: maker post-only
	}
	return true
}

// povFallbackToMaker: fallback maker hanya bila MIX aktif, POV dipakai,
// dan POV berakhir TANPA isi (isi parsial tidak ditambah).
func povFallbackToMaker(mixOn, usedPOV bool, filled string, buyErr error) bool {
	if !mixOn || !usedPOV || buyErr == nil {
		return false
	}
	f := strings.TrimSpace(filled)
	return f == "" || f == "0"
}
