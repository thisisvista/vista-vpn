package netstate

import "testing"

func TestReportClearsOperatorLabel(t *testing.T) {
	SetLabel("AS64500")
	if Label() != "AS64500" {
		t.Fatal("operator label was not set")
	}
	Report(true)
	if Label() != "" {
		t.Fatal("connected network report retained the previous operator label")
	}
	SetLabel("AS64501")
	Report(false)
	if Label() != "" {
		t.Fatal("disconnected network report retained the previous operator label")
	}
}
