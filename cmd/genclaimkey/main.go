package main

// cmd/genclaimkey: generate SATU keypair Ed25519 untuk klaim harian Polyester.
//
// Private key HANYA ditulis ke file .claim-private-key (mode 0600) di
// direktori kerja saat ini, dan TIDAK PERNAH dicetak ke stdout/log.
// Public key ditulis ke claim-public-key.txt (aman dibagikan) dan dicetak —
// inilah yang DWI daftarkan sendiri di UI Polyester ("Bring your own key").
//
// Menolak jalan kalau .claim-private-key sudah ada (jangan menimpa key lama
// tanpa revoke dulu di Polyester). Tidak butuh network / credential.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/genclaimkey
//
// Setelah itu DWI (bukan tool ini) mendaftarkan public key di UI Polyester:
// API Keys -> Add API Key -> Bring your own key, scope Main Account,
// attach policy: Daily Reward Status Read + Claim Daily Reward Write +
// VIP Status Read + Checkpoints Read + Reward Awards Read.
// Key ID (ak_...) yang dikembalikan dipakai sebagai POLYESTER_CLAIM_API_KEY_ID.

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

const (
	privatePath = ".claim-private-key"
	publicPath  = "claim-public-key.txt"
)

func main() {
	log.SetFlags(0)
	absPriv, err := filepath.Abs(privatePath)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stat(absPriv); err == nil {
		log.Fatalf("keypair sudah ada (%s). Hapus file itu dulu kalau memang mau generate ulang — dan revoke key lama di Polyester. Jangan generate dua kali tanpa revoke.", absPriv)
	}
	kp := auth.GenerateEd25519Keypair()
	privHex := kp.SecretKeyHex.Reveal()
	pubHex := kp.PublicKeyHex
	if privHex == "" || pubHex == "" {
		log.Fatal("keypair kosong (tidak seharusnya terjadi)")
	}
	// Tulis private DULU, mode 0600, tanpa pernah mencetaknya.
	if err := os.WriteFile(absPriv, []byte(privHex+"\n"), 0600); err != nil {
		log.Fatalf("tulis %s: %v", absPriv, err)
	}
	if err := os.Chmod(absPriv, 0600); err != nil {
		log.Fatalf("chmod %s: %v", absPriv, err)
	}
	if st, err := os.Stat(absPriv); err != nil || st.Mode().Perm()&0777 != 0600 {
		log.Fatalf("mode file %s bukan 0600, berhenti demi keamanan", absPriv)
	}
	absPub, err := filepath.Abs(publicPath)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(absPub, []byte(pubHex+"\n"), 0644); err != nil {
		log.Fatalf("tulis %s: %v", absPub, err)
	}
	fmt.Println("Keypair klaim dibuat.")
	fmt.Printf("Private key : %s (mode 0600, JANGAN dibagikan / JANGAN di-commit)\n", absPriv)
	fmt.Printf("Public key  : %s\n", absPub)
	fmt.Printf("PUBLIC KEY (daftarkan ini di UI Polyester):\n%s\n", pubHex)
	fmt.Println()
	fmt.Println("LANGKAH DWI DI UI POLYESTER (API Keys -> Add API Key -> Bring your own key):")
	fmt.Println("  1. Tempel public key di atas.")
	fmt.Println("  2. Scope: Main Account.")
	fmt.Println("  3. Attach policy dengan izin: Daily Reward Status Read, Claim Daily Reward Write,")
	fmt.Println("     VIP Status Read, Checkpoints Read, Reward Awards Read.")
	fmt.Println("  4. Simpan Key ID (ak_...) yang dikembalikan — dipakai sebagai POLYESTER_CLAIM_API_KEY_ID.")
	fmt.Println("  5. Key ini HANYA bisa klaim + baca status. Tidak bisa trading/withdraw/transfer.")
}
