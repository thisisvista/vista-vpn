package service

import "testing"

func TestParseWarpSNICandidatesFiltersAndDeduplicates(t *testing.T) {
	got, err := parseWarpSNICandidates([]byte("{\"warp\":{\"sni\":[\"Example.com\",\"bad name\",\"example.com\",\"chatgpt.com\"]}}"))
	if err != nil { t.Fatal(err) }
	if len(got) != 2 || got[0] != "example.com" || got[1] != "chatgpt.com" {
		t.Fatalf("unexpected SNI candidates: %#v", got)
	}
}

func TestParseWarpSNICandidatesRejectsMalformedManifest(t *testing.T) {
	if _, err := parseWarpSNICandidates([]byte("{")); err == nil {
		t.Fatal("expected malformed manifest error")
	}
}

func TestParseWarpSNICandidatesBoundsList(t *testing.T) {
	body := "{\"warp\":{\"sni\":["
	for i := 0; i < maxWarpSNICandidates+3; i++ {
		if i > 0 { body += "," }
		body += "\"host" + string(rune('a'+i)) + ".example\""
	}
	body += "]}}"
	got, err := parseWarpSNICandidates([]byte(body))
	if err != nil { t.Fatal(err) }
	if len(got) != maxWarpSNICandidates {
		t.Fatalf("expected at most %d names, got %d", maxWarpSNICandidates, len(got))
	}
}
