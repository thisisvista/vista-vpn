package service

import "testing"

func TestCloudflareTraceConfirmsWarp(t *testing.T) {
	for _, body := range []string{
		"fl=abc\nwarp=on\n",
		"fl=abc\nwarp=plus\n",
	} {
		if !cloudflareTraceConfirmsWarp(body) {
			t.Fatalf("expected WARP trace to be accepted: %q", body)
		}
	}
	for _, body := range []string{
		"fl=abc\nwarp=off\n",
		"fl=abc\n",
		"warp=onward\n",
	} {
		if cloudflareTraceConfirmsWarp(body) {
			t.Fatalf("unexpected WARP trace acceptance: %q", body)
		}
	}
}
