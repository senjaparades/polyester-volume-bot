# Poly Mode Volume — Polyester Testnet

Bot slot trading Go untuk **Polyester testnet saja** (chain 888169).
**Jangan pernah dijalankan di mainnet.**

## Tujuan dan strategi

Mode volume: mengejar volume perdagangan spot 30 hari untuk menaikkan
level VIP (fee makin murah). Profit per trade **bukan** tujuan utama,
yang penting siklus beli-jual berputar cepat dengan fee sekecil mungkin.

Konfigurasi mode volume (di `run-bot.sh` dan `config.go`):

- 6 slot, `FUNDS_FACTOR=0.99` (99% ekuitas dipakai, sisa 1% buffer fee)
- Beli maker post-only 0,5 bps di bawah harga (`BUY_OFFSET_BPS=0.5`)
- Jual tipis: floor profit 1 bps di atas harga beli (`MIN_PROFIT_BPS=1`,
  `SELL_BREAKEVEN_BPS=1`, `SELL_DOWNTREND_FLOOR_BPS=1`)
- Sell menunggu 1 menit di floor profit, lalu lepas pasar di menit ke-3
  (`SELL_PROFIT_MIN=1`, `SELL_TIMEOUT_MIN=3`), stop-loss 50 bps
- Screening dilonggarkan supaya slot tidak kosong:
  `MOMENTUM_MIN_BPS=-50`, `MAX_DIP_SLOTS=6`, `MIN_IMBALANCE=0.3`,
  `MIN_TOP_DEPTH_FACTOR=0.5`
- POV dan MIX mati (`POV=0`, `MIX=0`) supaya beli maker, bukan taker:
  fee siklus sekitar 10 bps (maker+maker), bukan 15,5 bps (taker+maker)
- OCO mati, stop-loss manual

## Risiko

Equity menyusut kena fee, bersih sekitar 9 bps per siklus. Pada volume
beberapa juta dolar sehari, susutnya bisa melebihi claim harian testnet
(sekitar 2.000 USDT) yang selama ini menambal saldo. Kalau claim berhenti,
mode ini menggerus equity cepat. Ini bot testnet untuk mengejar tier,
bukan strategi profit.

## Cara jalan

Butuh Go (lihat `go.mod`), lalu:

```bash
go build -o polyester-slot-bot-linux .
./run-bot.sh
```

`run-bot.sh` memuat konfigurasi mode volume dan menjalankan binary.
Secret dibaca dari file lokal `secrets.ps1` (format
`$env:NAMA = "nilai"`, izin 600) bila ada, atau dari environment
variable langsung.

Environment variable yang dibutuhkan (tanpa nilai di repo ini):

- `POLYESTER_API_KEY_ID`
- `POLYESTER_API_PRIVATE_KEY`
- `POLYESTER_ACCOUNT_ID`
- `POLYESTER_CLAIM_API_KEY_ID` dan `POLYESTER_CLAIM_API_PRIVATE_KEY`
  (untuk tool claim harian di `cmd/claimdaily`)

## Peringatan

- Testnet saja, jangan mainnet.
- Jangan commit secret, API key, private key, file `.env`,
  `secrets.ps1`, log, atau binary. `.gitignore` sudah menutupnya,
  tapi tetap periksa `git status` sebelum commit.
- Tool pendamping ada di `cmd/` (misalnya `vipcheck` untuk cek tier
  resmi, `claimdaily` untuk claim harian, `convertidle` untuk convert
  aset sisa ke USDT). Jalankan dengan `go run ./cmd/<nama>`.
