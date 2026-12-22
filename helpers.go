package main

// helpers.go: enam helper yang dipakai scanner_overview.go dan scanner_simple.go.
//
// Ditulis ulang dari pemakaiannya, BUKAN dari file asli polyester-bot.
// Signature ditebak dari pemanggilan:
//
//   env("KEY", "def")               -> string
//   envF("KEY", "800")              -> float64   (dipakai: int(envF(...)))
//   envB("KEY", "false")            -> bool
//   f(v)                            -> float64   (dipakai: f(*m.Volume24HUsdScaled))
//   logErr("*", "pesan", err)       -> dicatat ke log
//   withReqTimeout(ctx, d)          -> (context.Context, context.CancelFunc)
//
// Cek ulang dengan `go build` di mesin Anda; kalau tidak cocok, sesuaikan di sini.

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// env mengembalikan nilai environment variable, atau def jika kosong.
func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// envF membaca environment variable sebagai float64. Jika gagal parse atau non-finit, pakai def.
func envF(key, def string) float64 {
	raw := env(key, def)
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		v, _ = strconv.ParseFloat(def, 64)
	}
	return v
}

// envB membaca environment variable sebagai bool.
// Nilai true: "1", "true", "yes", "on" (tanpa membedakan huruf besar/kecil).
func envB(key, def string) bool {
	switch strings.ToLower(env(key, def)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// fWarn memastikan peringatan konversi f() hanya dicatat sekali, agar log tidak banjir.
var fWarn sync.Once

// f mengubah nilai numerik atau string angka menjadi float64.
// Dipakai untuk ranking volume saja. Nilai yang gagal diubah menjadi 0, dan
// peringatan dicatat sekali agar nilai 0 yang tidak diharapkan terlihat di log.
// TODO: tipe asli Volume24HUsdScaled belum diketahui. Jika berupa integer
// ter-scale, ranking tetap benar selama skalanya sama untuk semua pair.
func f(v any) float64 {
	switch x := v.(type) {
	case nil:
		return 0
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return failF(v)
		}
		return x
	case float32:
		v64 := float64(x)
		if math.IsNaN(v64) || math.IsInf(v64, 0) {
			return failF(v)
		}
		return v64
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case int32:
		return float64(x)
	case int16:
		return float64(x)
	case int8:
		return float64(x)
	case uint:
		return float64(x)
	case uint64:
		return float64(x)
	case uint32:
		return float64(x)
	case uint16:
		return float64(x)
	case uint8:
		return float64(x)
	case string:
		n, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return failF(v)
		}
		return n
	}
	// Tipe lain (misalnya tipe scaled dari SDK): coba lewat representasi teks.
	n, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v)), 64)
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
		return failF(v)
	}
	return n
}

func failF(v any) float64 {
	fWarn.Do(func() {
		log.Printf("[*] f: nilai bertipe %T tidak bisa diubah ke angka, dianggap 0 (contoh: %v)", v, v)
	})
	return 0
}

// logErr mencatat error dengan tag dan pesan. tag "*" dipakai untuk error non-pair.
func logErr(tag, msg string, err error) {
	if err == nil {
		return
	}
	log.Printf("[%s] %s: %v", tag, msg, err)
}

// withReqTimeout membuat context dengan batas waktu untuk satu request.
// Pemanggil wajib memanggil cancel() setelah selesai.
func withReqTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, d)
}