#!/bin/bash
# Launcher polyester-slot-bot (Linux).
# Membaca secret dari secrets.ps1 lokal (izin 600, TIDAK ikut repo) TANPA
# pernah menampilkan nilainya, lalu menjalankan binary Linux.
# Alternatif: set environment variable langsung, file secrets.ps1 opsional.
# Setting lain mengikuti run.ps1 (default), kecuali MAX_CYCLES=0 (tanpa batas)
# agar bot jalan terus di server.
set -u
DIR="$(cd "$(dirname "$0")" && pwd)"

# Proxy egress VM (dibaca dari file 600 perms; nilai tidak pernah di-log).
# Manual run di shell sudah punya env ini; systemd tidak, jadi dimuat di sini.
if [[ -f "$DIR/proxy.env" ]]; then
  set -a
  # shellcheck disable=SC1091
  source "$DIR/proxy.env"
  set +a
fi

if [[ -f "$DIR/secrets.ps1" ]]; then
# Parse baris PowerShell: $env:NAMA = "nilai"  ->  export NAMA="nilai"
# Nilai tidak pernah di-echo / di-log.
while IFS= read -r line || [[ -n "$line" ]]; do
  if [[ "$line" =~ ^\$env:([A-Za-z_][A-Za-z0-9_]*)[[:space:]]*=[[:space:]]*[\"\'](.*)[\"\'][[:space:]]*$ ]]; then
    export "${BASH_REMATCH[1]}"="${BASH_REMATCH[2]}"
  fi
done < "$DIR/secrets.ps1"
fi

export QUOTE_ASSET="USDT"
export MIN_ORDER="5"
# DWI 2026-12-17 23:11 WIB "maksimalkan balance yang ada": 0.95 -> 0.99.
# Sisa 1% buffer cukup untuk fee maker 3bps/fill + pembulatan qty;
# per-slot tetap dijepit available*FUNDS_FACTOR/nStart sehingga reserved
# ghost-fill tidak pernah jadi modal dan buy tidak melebihi cash bebas.
export FUNDS_FACTOR="0.99" # DWI 22 Des 2026 22:42 WIB: penggunaan balance maksimalkan, 6 slot mode volume, sisa 1% buffer fee/pembulatan
export LIVE_TOP_TREND="10"
export LIVE_TOP_GAIN="10"
export LIVE_TOP_LOSE="5"
export LIVE_MAX_PUMP_BPS="800"
export OVERVIEW_CACHE="60s"
export BUY_OFFSET_BPS="0.5"
export SELL_OFFSET_BPS="0"
export BOT_LIVE="1"
export MAX_CYCLES="0"
# MITIGASI BUG 2026-12-17 06:03 UTC: ETH-USDT dikeluarkan sementara.
# Buy ETH terisi 4x (04:44, 05:07, 05:55, 06:01 UTC) tetapi saldo ETH tetap
# 0.003453 dan USDT terkunci Reserved tanpa open order; equity bebas turun
# ~$5.169 -> ~$2.294. Jangan masukkan ETH lagi sebelum penyebab kredit/
# reserved di bursa jelas. Daftar = kandidat log terakhir minus ETH.
# Pengumuman Polyester 2026-12-18 malam (tangkapan layar DWI): ETH/USDT,
# BTC/USDT, dan USDC/USDT cancel-only sampai Minggu 2026-12-20 saat fix
# rilis, trade pair lain saja. BTC dikeluarkan sementara dari PAIRS supaya
# slot tidak berulang mencoba buy yang pasti ditolak (tercatat 4x gagal
# 23:07-23:11 WIB); BTC yatim 0,010065 tetap dicoba dijual berkala oleh
# relist yatim dan akan terjual begitu pair dibuka lagi. Masukkan BTC
# lagi sesudah fix Minggu terverifikasi pair tidak cancel-only.
export PAIRS="ETH-USDT,DOGE-USDT,SOL-USDT,XRP-USDT,BNB-USDT,WLD-USDT,LTC-USDT,BONK-USDT,AVAX-USDT,ZEC-USDT,HYPE-USDT,POL-USDT,ARB-USDT,ETC-USDT,TRX-USDT,XAUT-USDT"
# DWI 2026-12-17 15:13 WIB: nyalakan lagi TANPA ETH, modal kecil dari
# USDT available (~124,96) + claim harian; reserved ghost-fill TIDAK
# dihitung modal (freeQuoteBalance memakai Available, per-slot dijepit
# ke available*FUNDS_FACTOR/nStart). Guard keras: ETH tidak boleh masuk.
case ",$PAIRS," in
  *,BTC-USDT,*) echo "PAIRS mengandung BTC-USDT (cancel-only s.d. Minggu 2026-12-20), menolak start" >&2; exit 1 ;;
  *,USDC-USDT,*) echo "PAIRS mengandung USDC-USDT (cancel-only s.d. Minggu 2026-12-20), menolak start" >&2; exit 1 ;;
esac
# Circuit breaker ghost-fill: buy filled tanpa kredit saldo base dalam
# 30 detik -> pair di-blacklist untuk sisa umur proses (breaker.go).
export GHOST_FILL_CHECK_SEC="30"
export ICEBERG="0"
export OCO="0"
# Mode POV (2026-12-21, DWI: tambah POV seperti ICEBERG/OCO): POV=1 membuat
# beli slot memakai trigger Percentage of Volume menggantikan buy post-only.
# Default 0 (nonaktif). Rate/durasi hanya berlaku saat POV aktif.
export POV="0"
export POV_RATE_BPS="2000"
export POV_DURATION_MS="600000"
# Mode MIX (2026-12-21, DWI: "kamu mix aja, gimana baik dan lancarnya"):
# slot normal beli POV, slot dip/dislokasi beli maker post-only (harga
# keunggulan mode itu), POV tanpa isi fallback sekali ke maker. Jual tetap
# bertahap + stop-loss manual. MIX=0 kembali ke satu jalur beli.
export MIX="0"
# Gate Hummingbot (2026-12-10, DWI: "Pasang keduanya"): pagar pengaman screening.
# MAKER_FEE_BPS/TAKER_FEE_BPS = fee VIP 5 (maker 0,03% / taker 0,08%).
# MIN_NET_EDGE_BPS = edge bersih minimum (floor - fee maker x2).
# MIN_TOP_DEPTH_FACTOR = pengali perSlot untuk depth check top-3 ask.
export MAKER_FEE_BPS="5" # VIP 3 terverifikasi vipcheck 22 Des 2026 12:31 WIB, persetujuan DWI
export TAKER_FEE_BPS="10.5" # VIP 3
export MIN_NET_EDGE_BPS="-9"
export MIN_TOP_DEPTH_FACTOR="0.5" # DWI 22 Des 2026 22:52 WIB longgarkan screening mode volume
# Optimasi v2 (2026-12-03): screening arah + profit minimum per siklus.
# Dikalibrasi dari dry-run 14:42 WIB: spread riil 0.1-2.5 bps dan imbalance
# riil 0.4-0.5, jadi ambang dipasang longgar supaya bot tetap trading;
# perlindungan utama adalah momentum + floor profit minimum.
# MIN_PROFIT_BPS=12: fee maker VIP5 0.03% x 2 fill = 6 bps/siklus,
# jadi floor harus > 6 bps supaya siklus untung bersih (12 = 6 fee + 6 laba).
export MIN_PROFIT_BPS="1" # VIP3: POV taker10,5+maker5=15,5 + margin 1,5; maker+maker 10+7
# DIP-BUY (2026-12-03): pair jatuh tajam + pasar luas jatuh (BTC+ETH) = oversold,
# justru waktu baik masuk beli cari pantulan. Momentum pair <= -30 bps dan
# BTC <= -20 ATAU rata-rata (BTC+ETH)/2 <= -20 bps (P1, 2026-12-05: dulu
# harus BTC DAN ETH sama-sama <= -20, tapi ETH sering stabil saat BTC jatuh
# dalam sehingga dip-buy hampir tidak pernah terpicu); imbalance dilonggarkan
# ke 0.3 saat dip-buy.
export DIP_MOMENTUM_BPS="-30"
export DIP_MARKET_BPS="-20"
export DIP_MIN_IMBALANCE="0.3"
# REKOMENDASI 6-in-1 (2026-12-03 16:09 WIB, DWI: terapkan semua):
# - DIP_BOUNCE_MIN_BPS: dip-buy hanya kalau momentum 1 menit sudah datar/naik
#   (>= -2 bps) = konfirmasi pantulan, jangan beli saat masih terjun bebas.
# - MAX_DIP_SLOTS=1 (2026-12-06, DWI: favoritkan dislokasi — dip-buy paling
#   merugikan per evaluasi P1-P5, dikembalikan ke 1 slot; dulu 2 sejak P2
#   2026-12-05): maksimal 1 slot memegang posisi dip-buy bersamaan.
# - SELL_TIMEOUT_MIN=20: posisi tidak terjual dalam 20 menit -> lepas di
#   harga pasar supaya modal bebas (dulu 30, terlalu lama). Jual bertahap
#   (2026-12-03, DWI: "oke terapkan"): floor 12 bps (0-10 mnt, SELL_PROFIT_MIN)
#   -> break-even 8 bps (10-20 mnt, SELL_BREAKEVEN_BPS = fee maker 4+4)
#   -> jual pasar (>20 mnt). Stop-loss: bid jatuh >50 bps di bawah beli
#   (SELL_STOPLOSS_BPS) -> langsung jual pasar.
# UJI EXIT 5 MENIT (2026-12-06, DWI: "uji exit 5 menit dulu"): SELL_PROFIT_MIN
# 10 -> 5 — floor 12 bps hanya 0-5 mnt, lalu break-even 8 bps (5-20 mnt).
# Alasan: analisis 6 Des — trade terisi <5 mnt satu-satunya bucket
# net-positif (+$23,22, win 94,5%), bucket 5-20 mnt net -$101,79 (SL 33%).
# Evaluasi ~24 jam / ~600-900 trade loop-normal; bila bucket 5-20 mnt tidak
# membaik, kembalikan ke 10. Timeout pasar tetap 20 mnt, break-even tetap
# 8 bps, stop-loss 50 bps, P5 tidak berubah.
# - CLEANUP_ORPHAN_BUYS=1: batalkan order buy yatim saat startup.
export DIP_BOUNCE_MIN_BPS="-2"
export MAX_DIP_SLOTS="6" # DWI 22 Des 2026 22:52 WIB longgarkan screening mode volume
# Dislokasi vs index (tambahan): beli maker di bawah index kalau ask >=12 bps
# di bawah index; maks 2 slot dislokasi (2026-12-06, DWI: favoritkan dislokasi —
# mode paling untung per evaluasi P1-P5; dulu 1). Ambang diturunkan 15 -> 12 (DWI,
# 18:56 WIB) supaya sinyal seperti ZEC 14,7 bps ikut tertangkap. Floor jual
# jadi pas di index (beli index-12bps x 1,0012 = index), harga harus balik
# penuh ke index baru terjual. Filter index: tolak beli kalau ask >20 bps
# di atas index (P4, 2026-12-05: dulu 10 bps — ask sering 15-35 bps di atas
# index saat bounce, jadi penolak #1 dengan 230x penolakan).
export DISLOCATION_BPS="13" # VIP3: di atas fee siklus maker 10 bps
export MAX_DISLOCATION_SLOTS="2"
export INDEX_MAX_PREMIUM_BPS="20"
export SELL_TIMEOUT_MIN="3"
export SELL_PROFIT_MIN="1"
export SELL_BREAKEVEN_BPS="1" # break-even fee VIP3 maker 5x2
export SELL_STOPLOSS_BPS="50"
# Floor jual adaptif (P5, 2026-12-05): kalau momentum BTC 1 jam < -100 bps
# (downtrend kuat), floor jual tahap 1 posisi BARU diturunkan dari
# MIN_PROFIT_BPS ke floor downtrend supaya sell lebih cepat terisi sebelum
# harga jatuh ke stop-loss 50 bps. Posisi yang sudah ada tidak berubah
# floor-nya (floor dibaca sekali saat posisi dibuat). Saat BTC netral/naik,
# floor kembali MIN_PROFIT_BPS.
# Fallback 5 menit (2026-12-05, DWI: "Fallback 5 menit (simpel)"): kalau
# candle 1 jam gagal dibaca (feed mati), pakai momentum BTC 5 menit —
# kalau BTC turun >50 bps dalam 5 menit, floor jual tetap floor downtrend.
# 2026-12-21: floor downtrend 8 -> 20 bps. Angka 8 sisa era fee lama;
# fee VIP 0 sekarang maker 10 + maker 10 = 20 bps (= SELL_BREAKEVEN_BPS),
# jadi floor 8 berarti posisi baru saat downtrend pasti rugi fee.
# 20 = break-even maker; beli POV (taker 15 + maker 10 = 25 bps) masih
# sedikit di bawah fee-nya bila terjual pas di floor ini.
export SELL_DOWNTREND_BTC_1H_BPS="-100"
export SELL_DOWNTREND_FLOOR_BPS="1" # = break-even VIP3, 22 Des 2026
export SELL_DOWNTREND_BTC_5M_BPS="-50"
export CLEANUP_ORPHAN_BUYS="1"
# MIN_SPREAD_BPS diturunkan 0.5 -> 0.05 (2026-12-03): ETH spread-nya cuma
# 0.07 bps (sangat liquid) sehingga hampir selalu ditolak gate 0.5 bps —
# padahal spread tipis itu BAGUS untuk maker (biaya rendah). Gate 0.05 hanya
# menyaring orderbook yang praktis nol/stale.
export MIN_SPREAD_BPS="0.05"
export MIN_IMBALANCE="0.3" # DWI 22 Des 2026 22:52 WIB longgarkan screening mode volume
# MOMENTUM_MIN_BPS=-10 (P3, 2026-12-05: dulu 0 — momentum negatif kecil
# -4 s/d -17 bps ditolak 186x padahal bounce 1 menit sudah positif; ambang
# -10 bps memberi ruang untuk buy saat pair baru mulai memantul).
export MOMENTUM_MIN_BPS="-50" # DWI 22 Des 2026 22:52 WIB longgarkan screening mode volume
export SCREEN_TOP_LEVELS="10"

exec "$DIR/polyester-slot-bot-linux"
