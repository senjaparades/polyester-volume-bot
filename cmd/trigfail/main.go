package main

// Investigasi sementara (read-only): daftar trigger OCO yang FAILED dan
// tampilkan FailureReason-nya, untuk memahami kenapa 8 OCO gagal di
// 5 menit pertama setelah restart 01:05 WIB.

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
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[\"'](.*)[\"']\s*$`)

func loadSecrets(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		log.Fatalf("buka secrets: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := secretLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

func main() {
	sec := loadSecrets("../secrets.ps1")
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	keyID := sec["POLYESTER_API_KEY_ID"]
	privKey := sec["POLYESTER_API_PRIVATE_KEY"]
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         keyID,
		APIPrivateKey:    auth.NewSecret(privKey),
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
	// Daftar trigger dengan status failed (dan completed untuk pembanding).
	for _, status := range []string{"failed", "completed"} {
		var pageToken *string
		n := 0
		for {
			res, err := client.Triggers.List(ctx, nil, nil, nil, []string{status}, 100, pageToken)
			if err != nil {
				log.Fatalf("ListTriggers %s: %v", status, err)
			}
			for _, t := range res.Triggers {
				n++
				if n > 30 {
					break
				}
				qty, _ := t.Qty.Format()
				tp := t.TriggerPrice.Format()
				fmt.Printf("[%s] %-12s %-5s type=%-12s qty=%-16s trigPx=%-14s list=%s fail=%q\n",
					status, t.Symbol, t.Side, t.TriggerType, qty, tp, t.OrderListID, t.FailureReason)
			}
			if res.NextPageToken == "" || n > 30 {
				break
			}
			pageToken = &res.NextPageToken
		}
		fmt.Printf("TOTAL %s: %d (ditampilkan maks 30)\n", status, n)
	}
}
