package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func TestGenerateKeypairFormat(t *testing.T) {
	kp := auth.GenerateEd25519Keypair()
	if !hex64.MatchString(kp.PublicKeyHex) {
		t.Errorf("public key bukan 64 hex: %q", kp.PublicKeyHex)
	}
	// SecretKeyHex = seed 32 byte sebagai 64 hex (format yang dipakai APIPrivateKey).
	if !hex64.MatchString(kp.SecretKeyHex.Reveal()) {
		t.Error("secret key bukan 64 hex (seed 32 byte)")
	}
	// String() tidak boleh membocorkan secret.
	s := kp.String()
	if len(s) == 0 {
		t.Fatal("String() kosong")
	}
	// Secret tidak boleh muncul utuh di String().
	priv := kp.SecretKeyHex.Reveal()
	if len(priv) > 0 && strings.Contains(s, priv) {
		t.Error("String() membocorkan private key")
	}
	if !strings.Contains(s, kp.PublicKeyHex) {
		t.Error("String() harus tetap menampilkan public key")
	}
}
