package update

import (
	"crypto/ed25519"
	"errors"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func signVersion(r *release, v string) {
	r.sign()
	r.files[SumsFile] = append(r.files[SumsFile], []byte(versionPrefix+v+"\n")...)
	r.files[SigFile] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(r.priv, r.files[SumsFile])))
}

func TestManifestDownloadUsesExactURLsAndSurvivesRestart(t *testing.T) {
	r := newRelease(t, "1.2.3")
	name := "Vista-VPN-Windows-x64.zip"
	r.files[name] = r.files[AssetName(r.version)]
	delete(r.files, AssetName(r.version))
	signVersion(r, r.version)
	var paths []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		paths = append(paths, req.URL.RequestURI())
		file := map[string]string{"/metadata/checksums": SumsFile, "/metadata/signature": SigFile, "/fetch": name}[req.URL.Path]
		if file == "" {
			http.NotFound(w, req)
			return
		}
		w.Write(r.files[file])
	}))
	defer server.Close()
	source := Source{File: name, URL: server.URL + "/fetch?arch=x64", ChecksumsURL: server.URL + "/metadata/checksums", SignatureURL: server.URL + "/metadata/signature"}
	appDir, dataDir := appFolder(t, "1.0.0", true)
	opts := Options{DataDir: dataDir, AppDir: appDir, Current: "1.0.0", Transports: func() []http.RoundTripper {
		return []http.RoundTripper{server.Client().Transport}
	}}
	m := New(opts)
	if err := m.DownloadFrom(r.version, source); err != nil {
		t.Fatal(err)
	}
	if s := waitState(t, m); s.State != StateReady {
		t.Fatalf("download: %+v", s)
	}
	if strings.Join(paths, "|") != "/metadata/checksums|/metadata/signature|/fetch?arch=x64" {
		t.Fatalf("requested %v", paths)
	}
	restarted := New(opts)
	if s := restarted.Status(); s.State != StateReady || s.Version != r.version {
		t.Fatalf("restart: %+v", s)
	}
	pkg, err := restarted.checkPackage(r.version)
	if err != nil || filepath.Base(pkg) != name {
		t.Fatalf("package: %q %v", pkg, err)
	}
	unpacked := t.TempDir()
	if err := thePackage.unpack(pkg, unpacked); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(unpacked, thePackage.app)) != "app 1.2.3" {
		t.Fatal("wrong package unpacked")
	}
	// The normal install path must reuse this cached fixed-name archive,
	// preserving the installed copy's settings and uninstaller.
	installed(t, appDir, dataDir, "--hidden")
	var processes fakeProcesses
	processes.install(t)
	if err := Apply(dataDir); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(appDir, thePackage.app)) != "app 1.2.3" ||
		read(t, filepath.Join(dataDir, "config.json")) != "the user's settings" ||
		read(t, filepath.Join(appDir, "unins000.exe")) != "uninstaller" {
		t.Fatal("the fixed-name update did not preserve the installation")
	}
	write(t, pkg, "tampered")
	if _, err := restarted.checkPackage(r.version); err == nil {
		t.Fatal("changed package accepted before installation")
	}
}

func TestFixedPackageNeedsASignedMatchingVersion(t *testing.T) {
	for _, mode := range []string{"matching", "older", "missing", "tampered", "legacy alias"} {
		t.Run(mode, func(t *testing.T) {
			r := newRelease(t, "1.2.3")
			name := "Vista-VPN-Windows-x64.zip"
			r.files[name] = r.files[AssetName(r.version)]
			if mode != "legacy alias" {
				delete(r.files, AssetName(r.version))
			}
			switch mode {
			case "older":
				signVersion(r, "1.1.0")
			case "missing", "legacy alias":
				r.sign()
			default:
				signVersion(r, r.version)
			}
			if mode == "tampered" {
				r.files[SumsFile] = append(r.files[SumsFile], []byte("unsigned change")...)
			}
			srv := r.serve(t)
			base := srv.URL + "/releases/download/v" + r.version + "/"
			appDir, dataDir := appFolder(t, "1.0.0", false)
			m := newManager(appDir, dataDir)
			if err := m.DownloadFrom(r.version, Source{File: name, URL: base + name, ChecksumsURL: base + SumsFile, SignatureURL: base + SigFile}); err != nil {
				t.Fatal(err)
			}
			s := waitState(t, m)
			valid := mode == "matching" || mode == "legacy alias"
			if (s.State == StateReady) != valid {
				t.Fatalf("%s: %+v", mode, s)
			}
			if !valid {
				if _, err := os.Stat(m.versionDir(r.version)); !os.IsNotExist(err) {
					t.Fatalf("failed download retained: %v", err)
				}
			}
		})
	}
}

func TestManifestSourceRejectsUnsafeURLsAndPaths(t *testing.T) {
	base := Source{File: "package.zip", URL: "https://downloads.example/app", ChecksumsURL: "https://cdn.example/sums", SignatureURL: "https://cdn.example/sig"}
	if err := base.validate(); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{"http://example.com/app", "file:///tmp/app", "https://user:pass@example.com/app", "https://example.com/app#fragment", ""} {
		source := base
		source.URL = raw
		if source.validate() == nil {
			t.Errorf("accepted URL %q", raw)
		}
	}
	for _, name := range []string{"../package.zip", `..\package.zip`, "C:package.zip", "package.exe", "", "package.zip\n"} {
		source := base
		source.File = name
		if source.validate() == nil {
			t.Errorf("accepted file %q", name)
		}
	}
}


// githubFails models a network that cannot reach GitHub.
type githubFails struct {
	next  http.RoundTripper
	asked *[]string
}

func (g githubFails) RoundTrip(req *http.Request) (*http.Response, error) {
	*g.asked = append(*g.asked, req.URL.String())
	if strings.EqualFold(req.URL.Hostname(), "github.com") {
		return nil, errors.New("filtered in the test")
	}
	return g.next.RoundTrip(req)
}

type updateRoundTripFunc func(*http.Request) (*http.Response, error)

func (f updateRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestUpdatesComeThroughSignedMirrorsWhenGitHubIsFiltered(t *testing.T) {
	r := newRelease(t, "1.2.3")
	name := "Vista-VPN-Windows-x64.zip"
	r.files[name] = r.files[AssetName(r.version)]
	delete(r.files, AssetName(r.version))
	signVersion(r, r.version)
	github := "https://github.com/thisisvista/vista-vpn/releases/download/v1.2.3/"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		target, ok := strings.CutPrefix(req.URL.Path, "/good/")
		if !ok || !strings.HasPrefix(target, github) {
			http.NotFound(w, req)
			return
		}
		w.Write(r.files[fileOf(target)])
	}))
	defer server.Close()
	var asked []string
	transport := githubFails{next: server.Client().Transport, asked: &asked}
	source := Source{
		File: name, URL: github + name, ChecksumsURL: github + SumsFile,
		SignatureURL: github + SigFile,
		Mirrors: []string{server.URL + "/bad/", server.URL + "/good/"},
	}
	appDir, dataDir := appFolder(t, "1.0.0", true)
	m := New(Options{DataDir: dataDir, AppDir: appDir, Current: "1.0.0", Transports: func() []http.RoundTripper {
		return []http.RoundTripper{transport, transport}
	}})
	if err := m.DownloadFrom(r.version, source); err != nil {
		t.Fatal(err)
	}
	if s := waitState(t, m); s.State != StateReady {
		t.Fatalf("download through mirror: %+v", s)
	}
	if len(asked) < 3 || asked[0] != github+SumsFile || asked[1] != github+SumsFile ||
		!strings.HasSuffix(asked[len(asked)-1], "/good/"+github+name) {
		t.Fatalf("requested URLs: %v", asked)
	}

	// An explicit empty list disables defaults.
	appDir, dataDir = appFolder(t, "1.0.0", true)
	asked = nil
	none := source
	none.Mirrors = []string{}
	m = New(Options{DataDir: dataDir, AppDir: appDir, Current: "1.0.0", Transports: func() []http.RoundTripper {
		return []http.RoundTripper{transport}
	}})
	if err := m.DownloadFrom(r.version, none); err != nil {
		t.Fatal(err)
	}
	if s := waitState(t, m); s.State != StateFailed {
		t.Fatalf("without mirrors: %+v", s)
	}

	// A real GitHub refusal is not hidden by a mirror.
	appDir, dataDir = appFolder(t, "1.0.0", true)
	var notFoundAsked []string
	notFound := updateRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		notFoundAsked = append(notFoundAsked, req.URL.String())
		if strings.EqualFold(req.URL.Hostname(), "github.com") {
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody, Request: req}, nil
		}
		return server.Client().Transport.RoundTrip(req)
	})
	m = New(Options{DataDir: dataDir, AppDir: appDir, Current: "1.0.0", Transports: func() []http.RoundTripper {
		return []http.RoundTripper{notFound}
	}})
	if err := m.DownloadFrom(r.version, source); err != nil {
		t.Fatal(err)
	}
	if s := waitState(t, m); s.State != StateFailed || len(notFoundAsked) != 1 {
		t.Fatalf("a GitHub 404 must not be mirrored: %+v, asked %v", s, notFoundAsked)
	}

	if mirrors := (Source{}).mirrors(); len(mirrors) != 1 || mirrors[0] != "https://gh-proxy.org/" {
		t.Fatalf("default mirrors: %v", mirrors)
	}
	for _, mirror := range []string{"http://mirror.example/", "https://mirror.example", "https://mirror.example/?url=", "https://user:pass@mirror.example/"} {
		bad := source
		bad.Mirrors = []string{mirror}
		if bad.validate() == nil {
			t.Errorf("accepted unsafe mirror %q", mirror)
		}
	}
	other := Source{File: name, URL: "https://cdn.example/package.zip", ChecksumsURL: github + SumsFile, SignatureURL: github + SigFile}
	through, ok := other.through("https://mirror.example/")
	if !ok || through.URL != other.URL || through.ChecksumsURL != "https://mirror.example/"+github+SumsFile {
		t.Fatalf("through mirror: %+v", through)
	}
}
