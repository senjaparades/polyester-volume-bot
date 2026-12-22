package main

// twaptest: uji TWAP dua kaki Polyester nominal kecil lewat Swap API resmi.
// Mode: balances | quote SRC DST AMOUNT DUR_S SLICE_S | create SRC DST AMOUNT DUR_S SLICE_S | get SWAP_ID
import (
	"context"
	"fmt"
	"log"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	swapv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/swap/v1/swapv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

func loadSecrets(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("baca secrets: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "$env:") {
			parts := strings.SplitN(strings.TrimPrefix(line, "$env:"), "=", 2)
			if len(parts) == 2 {
				os.Setenv(strings.TrimSpace(parts[0]), strings.Trim(strings.TrimSpace(parts[1]), "\"'"))
			}
		}
	}
}

func e18(amount string) *big.Int {
	f, ok := new(big.Float).SetString(amount)
	if !ok {
		log.Fatalf("amount tidak valid: %s", amount)
	}
	f.Mul(f, big.NewFloat(1e18))
	n, _ := f.Int(nil)
	return n
}

func fmtE18(u interface{ GetHi() uint64; GetLo() uint64 }) string {
	if u == nil {
		return "0"
	}
	n := codecs.U128ToBig(u.GetHi(), u.GetLo())
	f := new(big.Float).SetInt(n)
	f.Quo(f, big.NewFloat(1e18))
	return f.Text('f', 10)
}

func main() {
	loadSecrets(os.ExpandEnv("$HOME/workspace/polyester-slot-bot/polyester-slot-bot/secrets.ps1"))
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
	_ = client.WaitForFundingCatalog(ctx)

	mode := os.Args[1]
	if mode == "balances" {
		res, err := client.Balances.List(ctx, "main", nil)
		if err != nil {
			log.Fatal(err)
		}
		for _, b := range res.Balances {
			s, _ := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
			v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
			if v != 0 {
				fmt.Printf("asset_id=%d trading=%s available=%s reserved=%s\n", b.AssetID, s, b.Available, b.Reserved)
			}
		}
		for _, sym := range []string{"BTC", "ETH", "USDT", "USDC", "SOL", "DOGE", "XRP", "LTC", "TRX", "AVAX", "ARB", "BONK", "HYPE", "ZEC", "XAUT", "POL"} {
			if id := client.Catalogs.LedgerIDForAsset(sym); id != nil {
				fmt.Printf("%s id=%d\n", sym, *id)
			}
		}
		return
	}

	creds, err := auth.LoadCredentials(os.Getenv("POLYESTER_API_KEY_ID"), os.Getenv("POLYESTER_API_PRIVATE_KEY"), false)
	if err != nil {
		log.Fatal(err)
	}
	factory := transport.NewFactory(transport.Config{
		APIURL:  "https://api.testnet.polyester.com",
		WSURL:   "wss://api.testnet.polyester.com",
		Timeout: 15 * time.Second,
	}, creds, nil)
	swapClient := swapv1connect.NewSwapServiceClient(factory.HTTP, factory.Config.APIURL, factory.ConnectOptions(true)...)

	if mode == "get" {
		id, _ := strconv.ParseUint(os.Args[2], 10, 64)
		resp, err := swapClient.GetSwap(ctx, connect.NewRequest(&swapv1.GetSwapRequest{Selector: &swapv1.GetSwapRequest_SwapId{SwapId: id}}))
		if err != nil {
			log.Fatalf("GetSwap: %v", err)
		}
		s := resp.Msg.GetSwap()
		fmt.Printf("swap_id=%d status=%s reason=%s terminal=%v executed=%s unspent=%s received=%s intermediate=%d remainder=%s\n",
			s.GetSwapId(), s.GetStatus(), s.GetReason(), s.GetIsTerminal(),
			fmtE18(s.GetExecutedAmountE18()), fmtE18(s.GetUnspentAmountE18()), fmtE18(s.GetReceivedAmountE18()),
			s.GetIntermediateAssetId(), fmtE18(s.GetIntermediateRemainderE18()))
		for _, l := range s.GetLegs() {
			fmt.Printf("leg=%d symbol_id=%d side=%s spent=%s received=%s fee=%s fee_asset=%d\n",
				l.GetLeg(), l.GetSymbolId(), l.GetSide(), fmtE18(l.GetSpentE18()), fmtE18(l.GetReceivedE18()), fmtE18(l.GetFeeE18()), l.GetFeeAssetId())
		}
		if p := s.GetProgress(); p != nil {
			fmt.Printf("progress slices=%d/%d\n", p.GetCompletedSlices(), p.GetTotalSlices())
		}
		return
	}

	srcSym, dstSym, amount := os.Args[2], os.Args[3], os.Args[4]
	durS, _ := strconv.ParseUint(os.Args[5], 10, 64)
	sliceS, _ := strconv.ParseUint(os.Args[6], 10, 64)
	srcID := client.Catalogs.LedgerIDForAsset(srcSym)
	dstID := client.Catalogs.LedgerIDForAsset(dstSym)
	if srcID == nil || dstID == nil {
		log.Fatalf("asset tidak ditemukan %s %s", srcSym, dstSym)
	}
	terms := &swapv1.SwapTerms{
		SourceAssetId:      *srcID,
		DestinationAssetId: *dstID,
		Amount:             &swapv1.SwapTerms_AmountE18{AmountE18: codecs.BigIntToU128Proto(e18(amount))},
		Execution: &swapv1.Execution{Strategy: &swapv1.Execution_Twap{Twap: &swapv1.TwapExecution{
			DurationMs: durS * 1000, SliceIntervalMs: sliceS * 1000,
		}}},
	}
	qresp, err := swapClient.QuoteSwap(ctx, connect.NewRequest(&swapv1.QuoteSwapRequest{Terms: terms, MaxSlippageBps: 100}))
	if err != nil {
		log.Fatalf("QuoteSwap %s->%s %s: %v", srcSym, dstSym, amount, err)
	}
	q := qresp.Msg.GetQuote()
	fmt.Printf("quote %s->%s amount=%s expected_out=%s min_out=%s intermediate=%d impact_bps=%d slices=%d legs=%d\n",
		srcSym, dstSym, amount, fmtE18(q.GetExpectedAmountOutE18()), fmtE18(q.GetMinAmountOutE18()),
		q.GetIntermediateAssetId(), q.GetPriceImpactBps(), q.GetTotalSlices(), len(q.GetLegs()))
	for _, l := range q.GetLegs() {
		fmt.Printf(" leg symbol_id=%d side=%s avg_price=%s impact_bps=%d\n", l.GetSymbolId(), l.GetSide(), l.GetAveragePrice(), l.GetPriceImpactBps())
	}
	if mode == "quote" {
		return
	}
	key := fmt.Sprintf("twaptest-%s-%s-%d", strings.ToLower(srcSym), strings.ToLower(dstSym), time.Now().UnixNano())
	cresp, err := swapClient.CreateSwap(ctx, connect.NewRequest(&swapv1.CreateSwapRequest{
		IdempotencyKey: key, Terms: terms, MinAmountOutE18: q.GetMinAmountOutE18(), QuoteExpiresAt: q.GetExpiresAt(),
	}))
	if err != nil {
		log.Fatalf("CreateSwap: %v", err)
	}
	s := cresp.Msg.GetSwap()
	fmt.Printf("created swap_id=%d status=%s\n", s.GetSwapId(), s.GetStatus())
}
