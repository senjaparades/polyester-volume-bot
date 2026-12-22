package main

// cmd/baldetail: baca saldo semua aset dengan rincian trading/funding/reserved/available (read-only).
import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*["'](.*)["']\s*$`)

func main() {
	sec := map[string]string{}
	f, err := os.Open("../secrets.ps1")
	if err != nil { log.Fatal(err) }
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := secretLine.FindStringSubmatch(strings.TrimSpace(sc.Text())); m != nil { sec[m[1]] = m[2] }
	}
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	client, err := polyester.New(polyester.Config{
		Environment: &polyester.TestnetEnvironment,
		APIKeyID: sec["POLYESTER_API_KEY_ID"],
		APIPrivateKey: auth.NewSecret(sec["POLYESTER_API_PRIVATE_KEY"]),
		DefaultAccountID: &accountID,
	})
	if err != nil { log.Fatal(err) }
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil { log.Fatal(err) }
	names := map[uint32]string{}
	for _, a := range []string{"USDT","USDC","BTC","ETH","LTC","SOL","BONK","DOGE","XRP","POL","HYPE","TRX","XAUT","ZEC","BNB","AVAX","ARB","ETC","BCH","SHIB","WLD"} {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil { names[*id] = a }
	}
	res, err := client.Balances.List(ctx, "main", nil)
	if err != nil { log.Fatal(err) }
	fmt.Printf("epoch=%d seq=%d\n", res.TradingEpoch, res.TradingSequence)
	for _, b := range res.Balances {
		fm := func(s string) string {
			if s == "" { return "-" }
			v, e := codecs.FormatLedgerU128(s, codecs.LedgerScale)
			if e != nil { return "ERR" }
			return v
		}
		name := names[b.AssetID]
		if name == "" { name = fmt.Sprintf("id=%d", b.AssetID) }
		fmt.Printf("%-5s trading=%s funding=%s reserved=%s available=%s\n", name, fm(b.Trading), fm(b.Funding), fm(b.Reserved), fm(b.Available))
	}
}
