package ui

import "testing"

func TestFormat(t *testing.T) {
	cases := map[float64]string{512 * KB: "512 KB", 3.4 * MB: "3.4 MB", 1.25 * GB: "1.25 GB", 0: "0 KB"}
	for in, want := range cases {
		if got := Bytes(in); got != want {
			t.Errorf("Bytes(%v) = %q, want %q", in, got, want)
		}
	}
	rem := map[float64]string{3900: "~1h 5m left", 200: "~3m 20s left", 12: "~12s left", 0: "finishing..."}
	for in, want := range rem {
		if got := Remaining(in); got != want {
			t.Errorf("Remaining(%v) = %q, want %q", in, got, want)
		}
	}
}
