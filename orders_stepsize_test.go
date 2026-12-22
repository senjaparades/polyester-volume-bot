package main

import (
	"errors"
	"math"
	"testing"
)

// isStepSizeErr: error validasi permanen bursa (qty tidak kelipatan step
// pair) harus dikenali supaya sellWithRetry membulatkan qty lalu coba lagi
// sekali, bukan mengulang qty yang sama sampai deadline.
func TestIsStepSizeErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"step size ARB", errors.New("pasang sell ARB-USDT: validation error: order.base_qty_scaled: quantity does not align with the pair step size"), true},
		{"kapital lain", errors.New("Quantity Does Not Align With The Pair Step Size"), true},
		{"below-minimum bukan step-size", errors.New("pasang sell DOGE-USDT: validation error: order.base_qty_scaled: quantity is below the pair minimum"), false},
		{"insufficient funds bukan step-size", errors.New("pasang sell POL-USDT: Insufficient funds."), false},
		{"timeout bukan step-size", errors.New("baca order abc: deadline_exceeded: context deadline exceeded"), false},
	}
	for _, tc := range cases {
		if got := isStepSizeErr(tc.err); got != tc.want {
			t.Errorf("%s: isStepSizeErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// floorToStepSize: qty dibulatkan ke bawah ke kelipatan step, tidak pernah ke atas.
func TestFloorToStepSize(t *testing.T) {
	cases := []struct {
		name string
		qty  float64
		step float64
		want float64
	}{
		{"ARB 85,723780 step 0,1", 85.72378, 0.1, 85.7},
		{"sudah kelipatan", 85.7, 0.1, 85.7},
		{"di bawah satu step", 0.05, 0.1, 0},
		{"step halus tidak berubah", 6.454015, 0.000001, 6.454015},
		{"step nol", 10, 0, 0},
		{"qty nol", 0, 0.1, 0},
	}
	for _, tc := range cases {
		if got := floorToStepSize(tc.qty, tc.step); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: floorToStepSize(%v, %v) = %v, want %v", tc.name, tc.qty, tc.step, got, tc.want)
		}
	}
}
