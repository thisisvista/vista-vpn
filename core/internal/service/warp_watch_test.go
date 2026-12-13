package service

import (
	"testing"
	"time"
)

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

func TestPathWatchDirectFailuresRequireThreeWithinTwoMinutes(t *testing.T) {
	var w pathWatch
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if w.noteDirectFailure(base) { t.Fatal("first failure must not trigger path recovery") }
	if w.noteDirectFailure(base.Add(30 * time.Second)) { t.Fatal("second failure must not trigger path recovery") }
	if !w.noteDirectFailure(base.Add(time.Minute)) { t.Fatal("third failure within two minutes must trigger path recovery") }
}

func TestPathWatchDirectFailuresExpireOutsideWindow(t *testing.T) {
	var w pathWatch
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if w.noteDirectFailure(base) { t.Fatal("first failure triggered recovery") }
	if w.noteDirectFailure(base.Add(3 * time.Minute)) { t.Fatal("expired failure must not count") }
	if w.noteDirectFailure(base.Add(3*time.Minute + time.Second)) { t.Fatal("second recent failure must not trigger recovery") }
}
