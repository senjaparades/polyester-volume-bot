package main

import "testing"

// clampMakerPrice: harga limit harus tetap maker terhadap book terbaru.
func TestClampMakerPrice(t *testing.T) {
	cases := []struct {
		name     string
		side     string
		px       string
		bid      string
		ask      string
		expected string
	}{
		// Buy di bawah ask -> tidak berubah.
		{"buy di bawah ask", "buy", "100.00", "100.00", "100.10", "100.00"},
		// Buy sama dengan ask -> dijepit ke ask - 1 tick.
		{"buy sama dengan ask", "buy", "100.10", "100.00", "100.10", "100.09"},
		// Buy di atas ask (harga basi) -> dijepit ke ask - 1 tick.
		{"buy di atas ask", "buy", "100.50", "100.00", "100.10", "100.09"},
		// Sell di atas bid -> tidak berubah.
		{"sell di atas bid", "sell", "100.20", "100.00", "100.10", "100.20"},
		// Sell sama dengan bid -> dijepit ke bid + 1 tick.
		{"sell sama dengan bid", "sell", "100.00", "100.00", "100.10", "100.01"},
		// Sell di bawah bid (floor basi) -> dijepit ke bid + 1 tick.
		{"sell di bawah bid", "sell", "99.50", "100.00", "100.10", "100.01"},
		// Harga tidak valid -> tidak berubah.
		{"px tidak valid", "buy", "abc", "100.00", "100.10", "abc"},
	}
	for _, tc := range cases {
		got := clampMakerPrice(tc.side, tc.px, tc.bid, tc.ask)
		if got != tc.expected {
			t.Errorf("%s: clampMakerPrice(%q,%q,%q,%q) = %q, mau %q",
				tc.name, tc.side, tc.px, tc.bid, tc.ask, got, tc.expected)
		}
	}
}
