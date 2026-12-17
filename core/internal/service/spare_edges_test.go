package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

func TestSpareEdgesAreIsolatedByNetworkIdentity(t *testing.T) {
	d := &Daemon{paths: DataPaths{Edges: filepath.Join(t.TempDir(), "edges.json")}}
	d.networkIdentity = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	first := savedEdges{ScannedAt: time.Now(), Edges: []proxy.EdgeResult{{IP: "23.235.42.42", MS: 120}}}
	if err := d.saveSpareEdges(first); err != nil { t.Fatal(err) }
	if got := d.savedEdgesForCurrentNetwork(); len(got.Edges) != 1 || got.Edges[0].IP != first.Edges[0].IP {
		t.Fatalf("saved edges not loaded for matching network: %+v", got)
	}
	d.networkIdentity = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if got := d.savedEdgesForCurrentNetwork(); len(got.Edges) != 0 {
		t.Fatalf("another network inherited spare edges: %+v", got.Edges)
	}
}

func TestApplySpareEdgesDiscardsResultsAfterNetworkChange(t *testing.T) {
	d := &Daemon{paths: DataPaths{Edges: filepath.Join(t.TempDir(), "edges.json")}}
	d.networkIdentity = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	oldNetwork := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	entry := savedEdges{ScannedAt: time.Now(), Edges: []proxy.EdgeResult{{IP: "23.235.42.42", MS: 120}}}
	applied, err := d.applySpareEdgesForNetwork(oldNetwork, entry)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("scan from the previous network was applied")
	}
	if got := d.savedEdgesForCurrentNetwork(); len(got.Edges) != 0 {
		t.Fatalf("previous network scan was saved under the current network: %+v", got.Edges)
	}
}
