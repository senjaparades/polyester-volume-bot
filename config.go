package main

// config.go: pusat konstanta dan pembacaan konfigurasi environment bot.

import (
	"log"
	"os"
	"strings"
	"time"
)

const (
	numSlots     = 6 // mode volume Wowo 22 Des 2026 (DWI): 5 -> 6 slot
	loopInterval = 5 * time.Second
	qtyDecimals  = 6
	skipCooldown = 60 * time.Second
	sellAttempts = 3
	orderTimeout = 10 * time.Minute
)

// fundsFactor: porsi saldo bebas yang dipakai untuk trading (sisanya cadangan).
// Dulu 0.75 (25% menganggur); naik ke 0.9 supaya modal lebih maksimal —
// total komitmen 4 slot = 90% saldo, sisa 10% cukup sebagai buffer karena
// order beli adalah limit di harga tetap (biaya aktual = qty x harga limit,
// tidak bergerak). Env FUNDS_FACTOR, default "0.9", dijepit 0.1-1.0.
func fundsFactor() float64 {
	v := envF("FUNDS_FACTOR", "0.9")
	if v < 0.1 {
		return 0.1
	}
	if v > 1.0 {
		return 1.0
	}
	return v
}

var requiredEnv = []string{
	"POLYESTER_ACCOUNT_ID",
	"POLYESTER_API_KEY_ID",
	"POLYESTER_API_PRIVATE_KEY",
}

type botConfig struct {
	Live        bool
	MaxCycles   int64
	PairFilter  map[string]bool
	QuoteAsset  string
	AccountID   string
	MinNotional float64
	TopTrend    int
	TopGain     int
	TopLose     int
	MaxPumpBps  float64
}

func loadBotConfig() botConfig {
	if miss := missingEnv(); len(miss) > 0 {
		log.Fatalf("environment variable belum diisi di sesi PowerShell ini: %s", strings.Join(miss, ", "))
	}

	return botConfig{
		Live:        os.Getenv("BOT_LIVE") == "1",
		MaxCycles:   int64(envF("MAX_CYCLES", "2")),
		PairFilter:  parsePairs(os.Getenv("PAIRS")),
		QuoteAsset:  quoteAsset(),
		AccountID:   os.Getenv("POLYESTER_ACCOUNT_ID"),
		MinNotional: envF("MIN_ORDER", "10"),
		TopTrend:    int(envF("LIVE_TOP_TREND", "5")),
		TopGain:     int(envF("LIVE_TOP_GAIN", "5")),
		TopLose:     int(envF("LIVE_TOP_LOSE", "5")),
		MaxPumpBps:  envF("LIVE_MAX_PUMP_BPS", "800"),
	}
}

func missingEnv() []string {
	var miss []string
	for _, k := range requiredEnv {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			miss = append(miss, k)
		}
	}
	return miss
}

func parsePairs(raw string) map[string]bool {
	out := map[string]bool{}
	for _, p := range strings.Split(raw, ",") {
		p = strings.ToUpper(strings.TrimSpace(p))
		if p != "" {
			out[p] = true
		}
	}
	return out
}