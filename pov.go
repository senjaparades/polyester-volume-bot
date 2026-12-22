package main

// pov.go: mode POV (Percentage of Volume), pola sama seperti ICEBERG/OCO —
// env POV=1 mengaktifkan (alias POV_BUY=1), default 0 (nonaktif). Saat aktif,
// beli slot memakai trigger POV bursa (POST /v1/triggers, terbukti live
// 2026-12-21: beli 1 SOL rate 10% selesai 2 slice) menggantikan buy
// post-only: bursa mengirim slice IOC limit mengikuti porsi volume pasar.
// Jual tetap jalur lama (limit + stop-loss manual / OCO bila aktif).
//
// Env tambahan: POV_RATE_BPS (default 1000 = 10%, dijepit 100-5000 sesuai
// batas bursa), POV_DURATION_MS (default 300000 = 5 menit, dijepit
// 60000-86400000). Harga limit POV = best ask saat mulai (atau harga
// dislokasi bila mode dislokasi), dibulatkan ke atas ke tick pair; slice
// tidak pernah membayar di atas limit itu. Harga beli yang dikembalikan ke
// pemanggil adalah harga limit (batas atas harga isi sebenarnya), jadi
// floor jual dihitung konservatif.
//
// Isi parsial aman: qty terisi (executedQty) dikembalikan apa adanya dan
// pemanggil hanya menjual qty itu; verifyBuyCredit di runSlot tetap menjaga
// ghost-fill. Pair terlarang USDC ditolak di sini juga (pertahanan
// berlapis di atas guard PAIRS di run-bot.sh).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

var povEnabled atomic.Bool

func setPOVEnabled(enabled bool) {
	povEnabled.Store(enabled)
}

func isPOVEnabled() bool {
	return povEnabled.Load()
}

type povConfig struct {
	Enabled    bool
	RateBps    int
	DurationMs int64
}

// povConfigFromEnv membaca konfigurasi POV dari getenv (dapat diuji tanpa
// menyentuh environment proses). Nilai tidak valid jatuh ke default, nilai
// di luar batas bursa dijepit.
func povConfigFromEnv(getenv func(string) string) povConfig {
	cfg := povConfig{RateBps: 1000, DurationMs: 300000}
	for _, k := range []string{"POV", "POV_BUY"} {
		switch strings.ToLower(strings.TrimSpace(getenv(k))) {
		case "1", "true", "yes", "y", "on":
			cfg.Enabled = true
		}
	}
	if v, err := strconv.Atoi(strings.TrimSpace(getenv("POV_RATE_BPS"))); err == nil {
		cfg.RateBps = v
	}
	if cfg.RateBps < 100 {
		cfg.RateBps = 100
	}
	if cfg.RateBps > 5000 {
		cfg.RateBps = 5000
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(getenv("POV_DURATION_MS")), 10, 64); err == nil {
		cfg.DurationMs = v
	}
	if cfg.DurationMs < 60000 {
		cfg.DurationMs = 60000
	}
	if cfg.DurationMs > 86400000 {
		cfg.DurationMs = 86400000
	}
	return cfg
}

func loadPOVConfig() povConfig {
	return povConfigFromEnv(os.Getenv)
}

// povForbiddenPair: pair yang tidak boleh dibeli bot (USDC stablecoin,
// fee pasti rugi; BTC dimasukkan lagi atas keputusan DWI 2026-12-22).
// Guard utama di run-bot.sh; ini lapis kedua khusus jalur POV.
func povForbiddenPair(symbol string) bool {
	base := strings.ToUpper(strings.TrimSpace(strings.SplitN(symbol, "-", 2)[0]))
	switch base {
	case "USDC":
		return true
	}
	return false
}

// povLimitPrice membulatkan harga ke atas ke kelipatan tick (tick tidak
// valid: harga apa adanya). Slice POV tidak boleh membayar di atas limit,
// jadi pembulatan selalu ke atas supaya limit tidak turun di bawah ask.
func povLimitPrice(px, tickStr string) string {
	val, err := strconv.ParseFloat(strings.TrimSpace(px), 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return ""
	}
	tick, terr := strconv.ParseFloat(strings.TrimSpace(tickStr), 64)
	if terr != nil || tick <= 0 || math.IsNaN(tick) || math.IsInf(tick, 0) {
		return strconv.FormatFloat(val, 'f', -1, 64)
	}
	rounded := math.Ceil(val/tick-1e-9) * tick
	dec := priceDecimals(strings.TrimSpace(tickStr))
	if dec > 12 {
		dec = 12
	}
	return strconv.FormatFloat(rounded, 'f', dec, 64)
}

// floorQtyToStepStr membulatkan qty ke bawah ke kelipatan step pair dan
// memformatnya dengan desimal step itu (BONK step "1" -> 0 desimal).
// Step tidak valid: qty diformat ke desimal yang diketahui pemanggil.
func floorQtyToStepStr(qty float64, stepStr string, fallbackDec int) string {
	step, err := strconv.ParseFloat(strings.TrimSpace(stepStr), 64)
	if err != nil || step <= 0 {
		return formatQtyWithDec(qty, fallbackDec)
	}
	floored := floorToStepSize(qty, step)
	dec := priceDecimals(strings.TrimSpace(stepStr))
	return strconv.FormatFloat(floored, 'f', dec, 64)
}

// povQtyForPair menyesuaikan qty POV ke step/desimal pair dari katalog
// sebelum trigger dibuat. Tanpa ini BONK (0 desimal) ditolak bursa:
// "qty supports at most 0 decimal places" (2026-12-20 21:23 UTC), POV
// berakhir tanpa isi dan slot bergantung fallback maker. Desimal yang
// dipelajari juga disimpan supaya sizeFor berikutnya langsung benar.
func povQtyForPair(c *polyester.Client, symbol string, qty float64) string {
	if c != nil && c.Catalogs != nil {
		if pc, ok := c.Catalogs.PairConstraintsForSymbol(symbol); ok && strings.TrimSpace(pc.StepSize) != "" {
			dec := priceDecimals(strings.TrimSpace(pc.StepSize))
			setQtyDecimals(symbol, dec)
			return floorQtyToStepStr(qty, pc.StepSize, dec)
		}
	}
	return formatQtyWithDec(qty, getQtyDecimals(symbol))
}

type povCreateRequest struct {
	Trigger struct {
		Symbol          string `json:"symbol"`
		Qty             string `json:"qty"`
		ClientTriggerID string `json:"clientTriggerId"`
		POV             struct {
			Side                 string `json:"side"`
			LimitPrice           string `json:"limitPrice"`
			ParticipationRateBps int    `json:"participationRateBps"`
			DurationMs           int64  `json:"durationMs"`
		} `json:"pov"`
	} `json:"trigger"`
}

type povCreateResponse struct {
	TriggerID       string `json:"triggerId"`
	ClientTriggerID string `json:"clientTriggerId"`
}

type povTriggerState struct {
	Status   string `json:"status"`
	POVState struct {
		ExecutedQty    string `json:"executedQty"`
		EligibleVolume string `json:"eligibleVolume"`
		SlicesPlaced   int    `json:"slicesPlaced"`
		BeyondLimit    bool   `json:"beyondLimit"`
	} `json:"povState"`
}

type povGetResponse struct {
	Trigger povTriggerState `json:"trigger"`
}

func parsePOVCreateResponse(body []byte) (string, error) {
	var r povCreateResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("parse respons buat POV: %w", err)
	}
	if r.TriggerID == "" {
		return "", fmt.Errorf("respons buat POV tanpa triggerId: %s", strings.TrimSpace(string(body)))
	}
	return r.TriggerID, nil
}

func parsePOVGetResponse(body []byte) (povTriggerState, error) {
	var r povGetResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return povTriggerState{}, fmt.Errorf("parse respons status POV: %w", err)
	}
	if r.Trigger.Status == "" {
		return povTriggerState{}, fmt.Errorf("respons status POV tanpa status: %s", strings.TrimSpace(string(body)))
	}
	return r.Trigger, nil
}

// povTerminal: status akhir trigger POV menurut dokumentasi bursa.
func povTerminal(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "COMPLETED", "CANCELED", "CANCELLED", "FAILED":
		return true
	}
	return false
}

const povAPIBase = "https://api.testnet.polyester.com"

// povCall mengirim request REST bertanda tangan API key yang sama dengan
// bot (auth.SignRequest, pola terbukti di cmd/povtest). Nilai kredensial
// tidak pernah dicatat ke log.
func povCall(ctx context.Context, method, url string, body []byte) ([]byte, error) {
	creds, err := auth.LoadCredentials(os.Getenv("POLYESTER_API_KEY_ID"), os.Getenv("POLYESTER_API_PRIVATE_KEY"), false)
	if err != nil {
		return nil, err
	}
	headers, err := auth.SignRequest(creds, method, url, body, "")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	resp, err := (&http.Client{Transport: tr, Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("POV %s %s: HTTP %d: %s", method, url, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return b, nil
}

// buyPOV membeli qtyDec lewat trigger POV. Mengembalikan bentuk yang sama
// dengan buyPostOnly: (qty terisi, harga beli, error). Isi parsial
// dikembalikan bersama error (kecuali COMPLETED) supaya pemanggil menjual
// hanya yang terisi. Durasi POV dijepit ke sisa deadline ctx supaya slot
// tidak menunggu melewati orderTimeout beli.
func buyPOV(ctx context.Context, c *polyester.Client, symbol, qtyDec string, dryRun bool, buyPxOverride string) (string, string, error) {
	if povForbiddenPair(symbol) {
		return "", "", fmt.Errorf("POV menolak pair terlarang %s", symbol)
	}
	rawQty, err := strconv.ParseFloat(qtyDec, 64)
	if err != nil || rawQty <= 0 {
		return "", "", fmt.Errorf("qty beli tidak valid %q", qtyDec)
	}
	cfg := loadPOVConfig()
	// Qty wajib kelipatan step pair (BONK 0 desimal) sebelum trigger dibuat.
	qtyDec = povQtyForPair(c, symbol, rawQty)
	if q, qerr := strconv.ParseFloat(qtyDec, 64); qerr != nil || q <= 0 {
		return "", "", fmt.Errorf("qty POV %s sesudah dibulatkan ke step jadi tidak valid %q", symbol, qtyDec)
	}

	_, ask, err := bestBidAsk(ctx, c, symbol)
	if err != nil {
		return "", "", err
	}
	limitPx := ask
	if buyPxOverride != "" {
		limitPx = buyPxOverride
	}
	limitPx = povLimitPrice(limitPx, tickSizeFor(c, symbol))
	if limitPx == "" {
		return "", "", fmt.Errorf("harga limit POV tidak valid untuk %s", symbol)
	}

	durationMs := cfg.DurationMs
	if dl, ok := ctx.Deadline(); ok {
		if remain := time.Until(dl).Milliseconds() - 5000; remain < durationMs {
			durationMs = remain
		}
	}
	if durationMs < 60000 {
		return "", "", fmt.Errorf("sisa waktu beli %d ms di bawah minimum durasi POV 60000 ms", durationMs)
	}

	if dryRun {
		log.Printf("DRY-RUN buy POV: %s qty=%s limit=%s rate=%dbps durasi=%dms", symbol, qtyDec, limitPx, cfg.RateBps, durationMs)
		return qtyDec, limitPx, nil
	}

	var reqBody povCreateRequest
	reqBody.Trigger.Symbol = symbol
	reqBody.Trigger.Qty = qtyDec
	reqBody.Trigger.ClientTriggerID = fmt.Sprintf("pov-%d", time.Now().UnixNano())
	if len(reqBody.Trigger.ClientTriggerID) > 36 {
		reqBody.Trigger.ClientTriggerID = reqBody.Trigger.ClientTriggerID[:36]
	}
	reqBody.Trigger.POV.Side = "BUY"
	reqBody.Trigger.POV.LimitPrice = limitPx
	reqBody.Trigger.POV.ParticipationRateBps = cfg.RateBps
	reqBody.Trigger.POV.DurationMs = durationMs
	body, err := json.Marshal(reqBody)
	if err != nil {
		return "", "", err
	}
	respBody, err := povCall(ctx, http.MethodPost, povAPIBase+"/v1/triggers", body)
	if err != nil {
		return "", "", err
	}
	triggerID, err := parsePOVCreateResponse(respBody)
	if err != nil {
		return "", "", err
	}
	log.Printf("[%s] POV terkirim: qty=%s limit=%s rate=%dbps durasi=%dms trigger=%s", symbol, qtyDec, limitPx, cfg.RateBps, durationMs, triggerID)

	// Pantau sampai terminal atau durasi + tenggang 30 detik. Trigger
	// kedaluwarsa sendiri di bursa saat durasi habis, jadi tidak ada order
	// yatim yang ditinggal; isi parsial tetap dikembalikan.
	waitUntil := time.Now().Add(time.Duration(durationMs)*time.Millisecond + 30*time.Second)
	var last povTriggerState
	for {
		getBody, gerr := povCall(ctx, http.MethodGet, povAPIBase+"/v1/triggers/"+triggerID, nil)
		if gerr != nil {
			if isForbiddenErr(gerr) {
				log.Printf("[%s] POV cek status 403, backoff 30 detik: %v", symbol, gerr)
				sleepCtx(ctx, 30*time.Second)
			} else {
				log.Printf("[%s] POV cek status gagal, coba lagi: %v", symbol, gerr)
				sleepCtx(ctx, 2*time.Second)
			}
		} else if st, perr := parsePOVGetResponse(getBody); perr != nil {
			log.Printf("[%s] POV status tidak terbaca: %v", symbol, perr)
			sleepCtx(ctx, 2*time.Second)
		} else {
			last = st
			if povTerminal(st.Status) {
				break
			}
			sleepCtx(ctx, 2*time.Second)
		}
		if ctx.Err() != nil || time.Now().After(waitUntil) {
			break
		}
	}

	filled := strings.TrimSpace(last.POVState.ExecutedQty)
	fillF, _ := strconv.ParseFloat(filled, 64)
	log.Printf("[%s] POV selesai: status=%s terisi=%s dari %s (slice=%d volumeLayak=%s) @limit %s trigger=%s",
		symbol, last.Status, filled, qtyDec, last.POVState.SlicesPlaced, last.POVState.EligibleVolume, limitPx, triggerID)
	if fillF <= 0 {
		return "", "", fmt.Errorf("POV %s berakhir tanpa isi (status %s)", symbol, last.Status)
	}
	if strings.EqualFold(last.Status, "COMPLETED") {
		return filled, limitPx, nil
	}
	// Parsial (kedaluwarsa/batal/gagal di tengah): kembalikan isi + error,
	// pemanggil lanjut menjual isi itu (pola sama seperti buyPostOnly).
	return filled, limitPx, fmt.Errorf("POV %s terisi parsial %s/%s (status %s)", symbol, filled, qtyDec, last.Status)
}
