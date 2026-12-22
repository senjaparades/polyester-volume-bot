package main

// scanner_simple.go: scanner sederhana untuk bot slot.
// Ambil TOP by volume (Trending) dan TOP by kenaikan (Gainer) dari data 24 jam,
// lalu gabungkan tanpa spread gate atau scoring.
//
// Memakai fetchOverview dan overviewRow dari scanner_overview.go, jadi file itu
// harus ada di package yang sama.

import (
	"context"
	"sort"
	"strings"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
)

// simpleCandidates mengembalikan daftar symbol kandidat, tanpa duplikat.
// topTrend: berapa pair teratas by volume. topGain: berapa pair teratas by kenaikan
// (hanya pair dengan kenaikan 24 jam di atas nol). topLose: berapa pair teratas
// by penurunan 24 jam (hanya pair dengan penurunan di bawah nol) — kandidat
// dip-buy: yang paling jatuh = paling oversold = paling besar pantulannya.
// quote: quote asset, misalnya "USDT". Stablecoin dan pair pump besar dibuang lebih dulu.
//
// Urutan hasil: trending dulu, lalu gainer, lalu loser. Pemilihan slot dilakukan oleh nextFree di main.go.
func simpleCandidates(ctx context.Context, c *polyester.Client, quote string, topTrend, topGain, topLose int, maxPump float64) ([]string, error) {
	ov, err := fetchOverview(ctx, c)
	if err != nil {
		return nil, err
	}

	q := strings.ToUpper(strings.TrimSpace(quote))
	if q == "" {
		q = "USDT"
	}
	if topTrend < 0 {
		topTrend = 0
	}
	if topGain < 0 {
		topGain = 0
	}

	rows := make([]overviewRow, 0, len(ov))
	gainers := make([]overviewRow, 0)
	losers := make([]overviewRow, 0)
	for sym, r := range ov {
		if !eligibleSym(sym, r, q, maxPump) {
			continue
		}
		if r.Symbol == "" {
			r.Symbol = sym
		}
		rows = append(rows, r)
		if r.Change24 > 0 {
			gainers = append(gainers, r)
		} else if r.Change24 < 0 {
			losers = append(losers, r)
		}
	}

	// Trending: volume tertinggi, tie-break symbol.
	byVol := append([]overviewRow(nil), rows...)
	sort.Slice(byVol, func(i, j int) bool {
		if byVol[i].Vol24USD != byVol[j].Vol24USD {
			return byVol[i].Vol24USD > byVol[j].Vol24USD
		}
		return byVol[i].Symbol < byVol[j].Symbol
	})

	// Gainer: kenaikan 24 jam tertinggi, tie-break symbol.
	sort.Slice(gainers, func(i, j int) bool {
		if gainers[i].Change24 != gainers[j].Change24 {
			return gainers[i].Change24 > gainers[j].Change24
		}
		return gainers[i].Symbol < gainers[j].Symbol
	})

	// Loser: penurunan 24 jam terbesar (paling negatif dulu), tie-break symbol.
	sort.Slice(losers, func(i, j int) bool {
		if losers[i].Change24 != losers[j].Change24 {
			return losers[i].Change24 < losers[j].Change24
		}
		return losers[i].Symbol < losers[j].Symbol
	})

	out := make([]string, 0, topTrend+topGain+topLose)
	seen := make(map[string]bool, topTrend+topGain+topLose)
	add := func(rs []overviewRow, n int) {
		for i := 0; i < n && i < len(rs); i++ {
			if !seen[rs[i].Symbol] {
				seen[rs[i].Symbol] = true
				out = append(out, rs[i].Symbol)
			}
		}
	}
	add(byVol, topTrend)
	add(gainers, topGain)
	add(losers, topLose)
	return out, nil
}