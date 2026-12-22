package main

// slots.go: manajemen state slot, cooldown, posisi yatim, dan kalkulasi ukuran order.

import (
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	slotsMu       sync.Mutex
	slots         = make([]string, numSlots)
	slotDip       = make([]bool, numSlots)
	slotDisloc    = make([]bool, numSlots)
	cooldownUntil = map[string]time.Time{}
	orphans       = map[string]string{}
	pairQtyDec    = map[string]int{}
	cyclesStarted atomic.Int64
)

// maxDipSlots: jumlah slot maksimal yang boleh memegang posisi dip-buy
// bersamaan. Env MAX_DIP_SLOTS, default "2" (P2, 2026-12-05: dulu "1" —
// peluang dip-buy sering datang bergerombol saat pasar jatuh luas, mis.
// XRP/ETC/ZEC sama-sama lolos tapi ditahan karena slot penuh) — sisanya
// untuk mode normal, supaya modal tidak habis semua di posisi dip yang
// nyangkut.
func maxDipSlots() int {
	n := int(envF("MAX_DIP_SLOTS", "2"))
	if n < 1 {
		return 1
	}
	if n > numSlots {
		return numSlots
	}
	return n
}

// dipSlotsActive menghitung slot yang sedang memegang posisi dip-buy.
func dipSlotsActive() int {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	n := 0
	for _, d := range slotDip {
		if d {
			n++
		}
	}
	return n
}

// setSlotDip menandai slot idx sebagai posisi dip-buy (atau bukan).
func setSlotDip(idx int, isDip bool) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if idx >= 0 && idx < len(slotDip) {
		slotDip[idx] = isDip
	}
}

// tryClaimDipSlot mengklaim slot idx untuk posisi dip-buy secara ATOMIK
// (cek jumlah + tandai dalam satu kunci). false kalau sudah mencapai
// MAX_DIP_SLOTS — pemanggil harus menahan slot (cooldown) dan kembali.
// Tanpa atomic claim, dua runSlot yang jalan bersamaan bisa sama-sama melihat
// jumlah 0 lalu sama-sama lanjut, sehingga batas 1 slot dilanggar.
func tryClaimDipSlot(idx int) bool {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	n := 0
	for _, d := range slotDip {
		if d {
			n++
		}
	}
	if n >= maxDipSlots() {
		return false
	}
	if idx >= 0 && idx < len(slotDip) {
		slotDip[idx] = true
	}
	return true
}

// tryClaimDislocationSlot mengklaim slot idx untuk posisi dislokasi secara
// ATOMIK. false kalau sudah mencapai MAX_DISLOCATION_SLOTS.
func tryClaimDislocationSlot(idx int) bool {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	n := 0
	for _, d := range slotDisloc {
		if d {
			n++
		}
	}
	if n >= maxDislocationSlots() {
		return false
	}
	if idx >= 0 && idx < len(slotDisloc) {
		slotDisloc[idx] = true
	}
	return true
}

// maxDislocationSlots: jumlah slot maksimal yang boleh memegang posisi
// dislokasi bersamaan. Env MAX_DISLOCATION_SLOTS, default "1" — seperti
// dip-buy, supaya modal tidak habis semua di posisi dislokasi.
func maxDislocationSlots() int {
	n := int(envF("MAX_DISLOCATION_SLOTS", "1"))
	if n < 1 {
		return 1
	}
	if n > numSlots {
		return numSlots
	}
	return n
}

// dislocationSlotsActive menghitung slot yang sedang memegang posisi dislokasi.
func dislocationSlotsActive() int {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	n := 0
	for _, d := range slotDisloc {
		if d {
			n++
		}
	}
	return n
}

// setSlotDislocation menandai slot idx sebagai posisi dislokasi (atau bukan).
func setSlotDislocation(idx int, isDisloc bool) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if idx >= 0 && idx < len(slotDisloc) {
		slotDisloc[idx] = isDisloc
	}
}

// clearSlot mengosongkan slot idx beserta tanda dip-nya. Dipakai saat slot selesai.
func clearSlot(idx int) {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if idx >= 0 && idx < len(slots) {
		slots[idx] = ""
	}
	if idx >= 0 && idx < len(slotDip) {
		slotDip[idx] = false
	}
	if idx >= 0 && idx < len(slotDisloc) {
		slotDisloc[idx] = false
	}
}

func slotsBusy() int {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	n := 0
	for _, s := range slots {
		if s != "" {
			n++
		}
	}
	return n
}

func orphanSnapshot() map[string]string {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	out := make(map[string]string, len(orphans))
	for k, v := range orphans {
		out[k] = v
	}
	return out
}

func setCooldown(symbol string, d time.Duration) {
	slotsMu.Lock()
	cooldownUntil[symbol] = time.Now().Add(d)
	slotsMu.Unlock()
}

func recordOrphan(symbol string, remaining float64) {
	dec := getQtyDecimals(symbol)
	slotsMu.Lock()
	orphans[symbol] = formatQtyWithDec(remaining, dec)
	slotsMu.Unlock()
}

// deleteOrphan menghapus pair dari daftar yatim (sudah terjual habis).
func deleteOrphan(symbol string) {
	slotsMu.Lock()
	delete(orphans, symbol)
	slotsMu.Unlock()
}

// clearCooldown menghapus cooldown pair supaya bisa langsung dibeli lagi.
func clearCooldown(symbol string) {
	slotsMu.Lock()
	delete(cooldownUntil, symbol)
	slotsMu.Unlock()
}

// heldSymbols mengembalikan pair yang sedang dipegang slot (tidak boleh dijual ulang).
func heldSymbols() map[string]bool {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	out := map[string]bool{}
	for _, s := range slots {
		if s != "" {
			out[s] = true
		}
	}
	return out
}

func getQtyDecimals(symbol string) int {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	if d, ok := pairQtyDec[symbol]; ok {
		return d
	}
	return qtyDecimals
}

func setQtyDecimals(symbol string, dec int) {
	if dec < 0 {
		dec = 0
	}
	slotsMu.Lock()
	pairQtyDec[symbol] = dec
	slotsMu.Unlock()
}

func lowerQtyDecimals(symbol string, current int) (int, bool) {
	candidates := []int{6, 4, 2, 1, 0}
	for _, d := range candidates {
		if d < current {
			setQtyDecimals(symbol, d)
			return d, true
		}
	}
	return 0, false
}

func formatQtyWithDec(rawQty float64, dec int) string {
	if dec < 0 {
		dec = 0
	}
	scale := math.Pow(10, float64(dec))
	floored := math.Floor(rawQty*scale+1e-9) / scale
	return strconv.FormatFloat(floored, 'f', dec, 64)
}

func isQtyPrecisionErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "decimal") || strings.Contains(msg, "step size")
}

func nextFree(cands []string) (string, bool) {
	held := map[string]bool{}
	for _, s := range slots {
		if s != "" {
			held[s] = true
		}
	}
	now := time.Now()
	for _, c := range cands {
		if held[c] || now.Before(cooldownUntil[c]) {
			continue
		}
		if _, blocked := pairBlacklist[c]; blocked {
			continue
		}
		if _, yatim := orphans[c]; yatim {
			continue
		}
		return c, true
	}
	return "", false
}

// sizeFor menghitung qty beli dari modal per slot dan harga bid terbaik.
// Bid didapat dari screening (checkDirection) supaya orderbook hanya dibaca
// SEKALI per calon, bukan dua kali (dulu sizeFor baca sendiri lalu screening
// baca lagi). ctx/client tidak lagi dibutuhkan di sini.
func sizeFor(symbol, bid string, perSlot, minNotional float64) (string, bool) {
	bidF, err := strconv.ParseFloat(bid, 64)
	if err != nil || bidF <= 0 {
		log.Printf("[%s] lewati: harga bid tidak valid %q", symbol, bid)
		return "", false
	}
	dec := getQtyDecimals(symbol)
	qtyStr := formatQtyWithDec(perSlot/bidF, dec)
	qty, err := strconv.ParseFloat(qtyStr, 64)
	if err != nil || qty <= 0 || qty*bidF < minNotional {
		log.Printf("[%s] lewati: modal %.2f menghasilkan nilai %.6f (dec=%d), di bawah minimum %.2f", symbol, perSlot, qty*bidF, dec, minNotional)
		return "", false
	}
	return qtyStr, true
}
