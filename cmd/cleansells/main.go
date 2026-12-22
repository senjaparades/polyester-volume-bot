package main

// cleansells: bersihkan sell order yang tertahan (stuck) di Polyester.
//  1. Batalkan sell order DUPLIKAT (pair + qty + harga sama, sisakan 1 yang terbaru).
//  2. Untuk posisi sell yang sudah lebih dari 30 menit (SELL_TIMEOUT_MIN) dan harga
//     pasar masih jauh di bawah floor: batalkan lalu jual di harga pasar (best bid,
//     postOnly=false) supaya modal bebas — sama seperti timeout jual di bot v3.
// Posisi yang masih muda (< 30 menit) dibiarkan (nanti kena timeout bot sendiri).
// Posisi yang harga pasarnya sudah dekat floor (< 20 bps) juga dibiarkan (akan terisi).
//
// Pemakaian: go run ./cmd/cleansells (baca secrets.ps1 sendiri, LIVE).
// HATI-HATI: ini menjual posisi di harga pasar (bisa rugi kecil vs harga beli).

import (
	"context"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func loadSecrets(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("baca secrets: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "$env:") {
			rest := strings.TrimPrefix(line, "$env:")
			parts := strings.SplitN(rest, "=", 2)
			if len(parts) == 2 {
				k := strings.TrimSpace(parts[0])
				v := strings.Trim(strings.TrimSpace(parts[1]), "\"'")
				os.Setenv(k, v)
			}
		}
	}
}

// placementTime mengambil waktu pasang order dari client order id
// format "slot-sell-<unixnano>-<seq>".
func placementTime(cid string) (time.Time, bool) {
	parts := strings.Split(cid, "-")
	if len(parts) < 3 {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(parts[len(parts)-2], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

func main() {
	loadSecrets("../secrets.ps1")
	accountID := os.Getenv("POLYESTER_ACCOUNT_ID")
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         os.Getenv("POLYESTER_API_KEY_ID"),
		APIPrivateKey:    auth.NewSecret(os.Getenv("POLYESTER_API_PRIVATE_KEY")),
		DefaultAccountID: &accountID,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}

	timeoutMin := 30.0
	if v := strings.TrimSpace(os.Getenv("SELL_TIMEOUT_MIN")); v != "" {
		if f, e := strconv.ParseFloat(v, 64); e == nil && f > 0 {
			timeoutMin = f
		}
	}
	log.Printf("timeout jual: %.0f menit", timeoutMin)

	orders, err := client.Orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Fatalf("ListOpen: %v", err)
	}
	type posKey struct{ sym, qty, px string }
	type sellOrder struct {
		oid    string
		sym    string
		qty    string
		px     string
		age    time.Duration
		placed time.Time
	}
	groups := map[posKey][]sellOrder{}
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		sym := ""
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sym = *s
		}
		qty, _ := o.LeavesQty.Format()
		px := o.Price.Format()
		placed, ok := placementTime(o.ClientOrderID)
		age := time.Duration(0)
		if ok {
			age = time.Since(placed)
		}
		k := posKey{sym, qty, px}
		groups[k] = append(groups[k], sellOrder{o.OrderID, sym, qty, px, age, placed})
	}

	for _, g := range groups {
		sort.Slice(g, func(i, j int) bool { return g[i].placed.After(g[j].placed) })
		keep := g[0]
		// 1. Batalkan duplikat (sisakan yang terbaru).
		for _, dup := range g[1:] {
			sym := dup.sym
			kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, cerr := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(dup.oid), &sym, nil, nil)
			cancel()
			if cerr != nil {
				log.Printf("[%s] batal duplikat %s gagal: %v", dup.sym, dup.oid, cerr)
			} else {
				log.Printf("[%s] batal duplikat sell %s qty=%s @%s (umur %.0f mnt)", dup.sym, dup.oid, dup.qty, dup.px, dup.age.Minutes())
			}
		}
		// 2. Kalau posisi sudah tua (> timeout) dan harga pasar masih jauh di
		// bawah floor, batalkan sisanya lalu jual di pasar.
		if keep.age.Minutes() < timeoutMin {
			log.Printf("[%s] biarkan (masih muda %.0f mnt < %.0f): qty=%s @%s", keep.sym, keep.age.Minutes(), timeoutMin, keep.qty, keep.px)
			continue
		}
		kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(kctx, keep.sym, 0)
		cancel()
		if berr != nil || !book.Available || len(book.Bids) == 0 {
			log.Printf("[%s] tidak bisa baca harga pasar, biarkan: qty=%s @%s", keep.sym, keep.qty, keep.px)
			continue
		}
		bestBid := book.Bids[0].Price.Format()
		for i := range book.Bids {
			if book.Bids[i].Price.Ticks() > book.Bids[0].Price.Ticks() {
				bestBid = book.Bids[i].Price.Format()
			}
		}
		bidF, _ := strconv.ParseFloat(bestBid, 64)
		pxF, _ := strconv.ParseFloat(keep.px, 64)
		if bidF <= 0 || pxF <= 0 {
			continue
		}
		gapBps := (pxF - bidF) / pxF * 10000
		if gapBps < 20 {
			log.Printf("[%s] biarkan (harga pasar dekat floor, gap %.0f bps): qty=%s @%s", keep.sym, gapBps, keep.qty, keep.px)
			continue
		}
		sym := keep.sym
		kctx2, cancel2 := context.WithTimeout(ctx, 10*time.Second)
		_, cerr := client.Orders.Cancel(kctx2, nil, models.OrderKeyByID(keep.oid), &sym, nil, nil)
		cancel2()
		if cerr != nil {
			log.Printf("[%s] batal sell tua %s gagal: %v", keep.sym, keep.oid, cerr)
			continue
		}
		log.Printf("[%s] batal sell tua %s qty=%s @%s (umur %.0f mnt, gap %.0f bps) -> jual pasar @%s", keep.sym, keep.oid, keep.qty, keep.px, keep.age.Minutes(), gapBps, bestBid)
		tif := "gtc"
		price := models.PriceFromDecimal(bestBid)
		cid := fmt.Sprintf("cleansells-%d", time.Now().UnixNano())
		kctx3, cancel3 := context.WithTimeout(ctx, 10*time.Second)
		res, merr := client.Orders.Create(kctx3, models.CreateOrderRequest{
			Symbol:        &sym,
			Side:          "sell",
			OrderType:     "limit",
			TIF:           &tif,
			Qty:           models.QtyFromDecimal(keep.qty),
			Price:         &price,
			PostOnly:      false,
			ClientOrderID: &cid,
		}, nil)
		cancel3()
		if merr != nil {
			log.Printf("[%s] jual pasar gagal: %v", keep.sym, merr)
			continue
		}
		log.Printf("[%s] jual pasar terkirim qty=%s @%s oid=%s", keep.sym, keep.qty, bestBid, res.OrderID)
	}
	log.Println("selesai")
}
