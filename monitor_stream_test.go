package main

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

// Konfirmasi fill via stream (2026-12-10): order yang terminal menurut
// stream harus bisa dibaca kembali lewat streamTerminal, supaya
// waitUntilTerminalOrTimeout tidak perlu menunggu REST GetOrder yang
// timeout terus saat badai.
func TestStreamTerminalRecordsFilledOrder(t *testing.T) {
	tr := newOrderTracker(nil)

	filled := models.Order{
		OrderID:      "oid-fill",
		Status:       "filled",
		TerminalTsNs: "123",
		Version:      1,
		CumQty:       models.MustQtyScaled(1_500_000).WithScale(6),
	}
	tr.applyUnit(realtime.OrderUnit{Orders: []models.Order{filled}})

	got, ok := tr.streamTerminal("oid-fill")
	if !ok {
		t.Fatal("streamTerminal(oid-fill) = false, want true")
	}
	if got.OrderID != "oid-fill" || got.Status != "filled" {
		t.Errorf("streamTerminal = %+v, want id=oid-fill status=filled", got)
	}
	if q := filledQty(got); q != "1.5" {
		t.Errorf("filledQty(streamTerminal) = %q, want %q", q, "1.5")
	}

	// Order yang belum terminal TIDAK boleh dianggap fill via stream.
	live := models.Order{OrderID: "oid-live", Status: "open", Version: 1}
	tr.applyUnit(realtime.OrderUnit{Orders: []models.Order{live}})
	if _, ok := tr.streamTerminal("oid-live"); ok {
		t.Error("streamTerminal(oid-live) = true, want false (belum terminal)")
	}
	if _, ok := tr.streamTerminal("oid-tidak-ada"); ok {
		t.Error("streamTerminal(oid-tidak-ada) = true, want false")
	}

	// Snapshot berikutnya hanya berisi order aktif — bukti fill via stream
	// harus tetap tersimpan (tidak hilang saat orders diganti snapshot).
	tr.applySnapshot(realtime.OrderSnapshot{Orders: []models.Order{live}})
	if _, ok := tr.streamTerminal("oid-fill"); !ok {
		t.Error("streamTerminal(oid-fill) hilang setelah snapshot, want tetap ada")
	}

	// Unit versi lama tidak boleh menimpa bukti terminal yang sudah dicatat.
	stale := models.Order{
		OrderID:      "oid-fill",
		Status:       "open",
		TerminalTsNs: "",
		Version:      0,
		CumQty:       models.MustQtyScaled(100_000).WithScale(6),
	}
	tr.applyUnit(realtime.OrderUnit{Orders: []models.Order{stale}})
	got, ok = tr.streamTerminal("oid-fill")
	if !ok || got.Status != "filled" {
		t.Errorf("streamTerminal setelah unit basi = (%+v, %v), want status=filled", got, ok)
	}
}
