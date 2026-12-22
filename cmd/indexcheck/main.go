package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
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
				os.Setenv(strings.TrimSpace(parts[0]), strings.Trim(strings.TrimSpace(parts[1]), "\"'"))
			}
		}
	}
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
	res, err := client.MarketOverview.List(ctx, nil, 200, "", false, "")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("DISLOKASI LANGSUNG (ambang 12 bps seperti Om BOWO):")
	fmt.Println("pair | index | bestBid | bestAsk | ask-vs-index | bid-vs-index | sinyal")
	for _, m := range res.Markets {
		if !strings.HasSuffix(m.Symbol, "-USDT") || strings.HasPrefix(m.Symbol, "USDC-") {
			continue
		}
		idxStr := m.IndexPrice.Format()
		idx, err := strconv.ParseFloat(idxStr, 64)
		if err != nil || idx <= 0 {
			continue
		}
		bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(bctx, m.Symbol, 0)
		cancel()
		if berr != nil || !book.Available || len(book.Bids) == 0 || len(book.Asks) == 0 {
			continue
		}
		bestBid, bestAsk := -1.0, math.MaxFloat64
		for _, l := range book.Bids {
			if p, e := strconv.ParseFloat(l.Price.Format(), 64); e == nil && p > bestBid {
				bestBid = p
			}
		}
		for _, l := range book.Asks {
			if p, e := strconv.ParseFloat(l.Price.Format(), 64); e == nil && p < bestAsk {
				bestAsk = p
			}
		}
		askBps := (bestAsk - idx) / idx * 10000
		bidBps := (bestBid - idx) / idx * 10000
		sinyal := "-"
		if askBps <= -12 {
			sinyal = "BELI (ask murah)"
		} else if bidBps >= 12 {
			sinyal = "JUAL (bid premium)"
		}
		fmt.Printf("%-10s idx=%-14s bid=%-14.6g ask=%-14.6g ask %+.1f bps, bid %+.1f bps  %s\n",
			m.Symbol, idxStr, bestBid, bestAsk, askBps, bidBps, sinyal)
	}
}
