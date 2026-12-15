package service

import "testing"

func TestParseWarpTraceRequiresConfirmedWARPExit(t *testing.T) {
	got := parseWarpTrace([]byte("fl=123\nip=198.51.100.8\nloc=IR\ncolo=FRA\nwarp=on\n"))
	if !got.OK || got.IP != "198.51.100.8" || got.Country != "IR" || got.Colo != "FRA" {
		t.Fatalf("unexpected WARP trace result: %+v", got)
	}
}

func TestParseWarpTraceRejectsDirectOrInvalidExit(t *testing.T) {
	for _, body := range []string{
		"ip=198.51.100.8\nloc=IR\ncolo=FRA\nwarp=off\n",
		"ip=not-an-ip\nloc=IR\ncolo=FRA\nwarp=on\n",
		"loc=IR\ncolo=FRA\nwarp=on\n",
	} {
		if got := parseWarpTrace([]byte(body)); got.OK || got.IP != "" {
			t.Errorf("parseWarpTrace(%q) = %+v, want a failed result without an IP", body, got)
		}
	}
}

func TestParseWarpTraceToleratesMissingOptionalLocation(t *testing.T) {
	got := parseWarpTrace([]byte("ip=2001:db8::1\nwarp=plus\n"))
	if !got.OK || got.IP != "2001:db8::1" || got.Country != "" || got.Colo != "" {
		t.Fatalf("unexpected partial WARP trace result: %+v", got)
	}
}
