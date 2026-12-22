package main

// monitor.go: memantau status order lewat private order stream (websocket).
//
// Yang sudah terverifikasi:
//   client.Orders.Subscribe(ctx, accountID) -> sub; sub.Messages(); sub.Close()
//   realtime.OrderStreamEvent: OrderStreamConnected, OrderStreamDisconnected,
//     OrderSnapshot, OrderReady, OrderUnit, OrderStale, OrderStreamError
//   OrderSnapshot.Orders dan OrderUnit.Orders berisi []models.Order
//   models.Order: OrderID, ClientOrderID, Status, Version, TerminalTsNs
//   Versi lebih tinggi selalu lebih baru. RemovedOrderIDs BUKAN berarti batal.
//   Izin ditolak (permission_denied) tidak hilang dengan sendirinya; SDK menyarankan
//   memperbaiki izin key, bukan mencoba ulang.
//
// Log "tersambung" hanya muncul setelah OrderSnapshot diterima, karena Subscribe
// bisa sukses lebih dulu sebelum server menolak.

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/realtime"
)

const (
	staleAfter    = 5 * time.Minute  // tanpa event selama ini -> subscribe ulang (server tidak kirim event saat order tidak berubah)
	resubDelay    = 2 * time.Second  // jeda subscribe ulang untuk gangguan biasa
	permDeniedGap = 60 * time.Second // jeda jika izin ditolak
)

// orderTracker menyimpan order terakhir per OrderID.
type orderTracker struct {
	mu     sync.Mutex
	orders map[string]models.Order
	ended  map[string]bool
	// terminal menyimpan order yang sudah terminal menurut stream (TerminalTsNs
	// terisi). Disimpan terpisah dari orders karena snapshot berikutnya hanya
	// berisi order aktif -- tanpa ini, bukti fill via stream hilang saat
	// snapshot baru datang. Dipakai waitUntilTerminalOrTimeout (orders.go)
	// sebagai sumber kebenaran kedua saat REST GetOrder timeout terus
	// (perbaikan 2026-12-10: konfirmasi fill via stream).
	terminal map[string]models.Order
	onEnd    func(models.Order)
}

// streamTracker adalah tracker global yang dipasang main.go, supaya
// waitUntilTerminalOrTimeout bisa mengecek fill via stream tanpa mengubah
// signature postOnceUntilFilled. nil kalau stream belum jalan.
var streamTracker *orderTracker

func newOrderTracker(onEnd func(models.Order)) *orderTracker {
	return &orderTracker{
		orders:   map[string]models.Order{},
		ended:    map[string]bool{},
		terminal: map[string]models.Order{},
		onEnd:    onEnd,
	}
}

// collectEnded menandai order yang baru selesai (TerminalTsNs terisi). Harus dipanggil sambil memegang mu.
func (t *orderTracker) collectEnded(list []models.Order) []models.Order {
	var out []models.Order
	for _, o := range list {
		if o.TerminalTsNs != "" && !t.ended[o.OrderID] {
			t.ended[o.OrderID] = true
			t.terminal[o.OrderID] = o
			out = append(out, o)
		}
	}
	return out
}

// streamTerminal mengembalikan order yang sudah terminal menurut stream
// (TerminalTsNs terisi), beserta bukti terisinya (CumQty). ok=false kalau
// stream belum pernah melihat order itu terminal -- pemanggil tetap harus
// cek via REST. Hanya order terminal yang dipercaya: fill parsial yang
// masih live TIDAK dikembalikan, supaya tidak dianggap selesai padahal
// sisanya masih antre di bursa.
func (t *orderTracker) streamTerminal(orderID string) (models.Order, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	o, ok := t.terminal[orderID]
	return o, ok
}

func (t *orderTracker) applySnapshot(s realtime.OrderSnapshot) {
	t.mu.Lock()
	t.orders = make(map[string]models.Order, len(s.Orders))
	for _, o := range s.Orders {
		if o.OrderID != "" {
			t.orders[o.OrderID] = o
		}
	}
	ended := t.collectEnded(s.Orders)
	n := len(t.orders)
	t.mu.Unlock()

	log.Printf("websocket order: snapshot diterima, %d order aktif (stream berjalan)", n)
	t.notify(ended)
}

func (t *orderTracker) applyUnit(u realtime.OrderUnit) {
	t.mu.Lock()
	var changed []models.Order
	for _, o := range u.Orders {
		if o.OrderID == "" {
			continue
		}
		if prev, had := t.orders[o.OrderID]; had && prev.Version > o.Version {
			continue // versi lama
		}
		t.orders[o.OrderID] = o
		changed = append(changed, o)
	}
	for _, id := range u.RemovedOrderIDs {
		// Keluar dari live view. Bukan berarti batal; status akhir perlu dibaca dari riwayat.
		log.Printf("order keluar dari live view: %s", id)
	}
	ended := t.collectEnded(changed)
	t.mu.Unlock()

	t.notify(ended)
}

func (t *orderTracker) notify(list []models.Order) {
	if t.onEnd == nil {
		return
	}
	for _, o := range list {
		t.onEnd(o)
	}
}

// handleEvent memproses satu event. keepGoing=false berarti subscription harus dibuka ulang
// setelah jeda backoff.
func handleEvent(ev realtime.OrderStreamEvent, tr *orderTracker) (keepGoing bool, backoff time.Duration) {
	switch e := ev.(type) {
	case realtime.OrderSnapshot:
		tr.applySnapshot(e)
	case realtime.OrderUnit:
		tr.applyUnit(e)
	case realtime.OrderStreamDisconnected:
		log.Println("websocket order: terputus")
		return false, resubDelay
	case realtime.OrderStreamError:
		msg := fmt.Sprint(e)
		if strings.Contains(msg, "permission_denied") {
			log.Printf("websocket order: izin ditolak (permission_denied). Periksa Permissions API key di aplikasi Polyester. Coba lagi tiap %v.", permDeniedGap)
			return false, permDeniedGap
		}
		log.Printf("websocket order error: %s", msg)
		return false, resubDelay
	case realtime.OrderStale:
		log.Println("websocket order: stale, subscribe ulang")
		return false, resubDelay
	default:
		// OrderStreamConnected, OrderReady: tidak perlu aksi.
	}
	return true, 0
}

// watchOrders berjalan terus: subscribe, baca event, dan subscribe ulang jika putus.
func watchOrders(ctx context.Context, c *polyester.Client, accountID string, tr *orderTracker) {
	for ctx.Err() == nil {
		sub, err := c.Orders.Subscribe(ctx, accountID)
		if err != nil {
			if strings.Contains(err.Error(), "permission_denied") {
				log.Printf("websocket order gagal disubscribe (permission_denied): %v. Coba lagi tiap %v.", err, permDeniedGap)
				sleepCtx(ctx, permDeniedGap)
			} else {
				log.Printf("websocket order gagal disubscribe: %v", err)
				sleepCtx(ctx, resubDelay)
			}
			continue
		}

		backoff := resubDelay
		lastEvent := time.Now()
		tick := time.NewTicker(staleAfter / 3)
		alive := true
		for alive && ctx.Err() == nil {
			select {
			case ev, ok := <-sub.Messages():
				if !ok {
					log.Println("websocket order: channel tertutup, subscribe ulang")
					alive, backoff = false, resubDelay
					continue
				}
				lastEvent = time.Now()
				alive, backoff = handleEvent(ev, tr)
			case <-tick.C:
				if time.Since(lastEvent) > staleAfter {
					log.Printf("websocket order: tidak ada event selama %v, subscribe ulang", staleAfter)
					alive, backoff = false, resubDelay
				}
			case <-ctx.Done():
				alive = false
			}
		}
		tick.Stop()
		sub.Close()
		sleepCtx(ctx, backoff)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}