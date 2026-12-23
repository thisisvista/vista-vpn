package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/egress"
)

const operatorLookupTimeout = 2500 * time.Millisecond
const operatorResponseLimit = 64 << 10

// detectNetworkOperatorKey reads ASN metadata over the direct physical route.
// Cloudflare's speed-test metadata is preferred; ipwho.is is a fallback when
// Cloudflare's metadata endpoint is unavailable. Only a one-way digest is
// returned, so raw ASN, ISP name, and public IP are never persisted.
func detectNetworkOperatorKey(parent context.Context) (string, error) {
	key, _, err := detectNetworkOperator(parent)
	return key, err
}

// detectNetworkOperator reads the opaque ASN key and a transient country code
// from the same Cloudflare metadata request. Country is never persisted.
func detectNetworkOperator(parent context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if asn, country, err := fetchCloudflareNetworkMetadata(ctx); err == nil {
		return operatorKeyFromASN(asn), country, nil
	}
	asn, err := fetchIPWhoASN(ctx)
	if err != nil { return "", "", fmt.Errorf("operator metadata unavailable from Cloudflare and ipwho.is: %w", err) }
	return operatorKeyFromASN(asn), "", nil
}

func operatorHTTPClient() *http.Client {
	transport := &http.Transport{
		DialContext: egress.ClientDialer(2 * time.Second).DialContext,
		ForceAttemptHTTP2: true,
	}
	return &http.Client{Transport: transport, Timeout: operatorLookupTimeout}
}

// fetchCloudflareOperatorDisplay obtains a human-readable network label only
// for an explicit WARP diagnostics request. The label is returned to the app
// but never persisted; network memory continues to store only the one-way key.
func fetchCloudflareOperatorDisplay(parent context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(parent, operatorLookupTimeout)
	defer cancel()
	client := operatorHTTPClient()
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://speed.cloudflare.com/meta", nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://speed.cloudflare.com/")
	resp, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("Cloudflare metadata returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, operatorResponseLimit+1))
	if err != nil {
		return "", "", err
	}
	if len(body) > operatorResponseLimit {
		return "", "", fmt.Errorf("Cloudflare metadata response is too large")
	}
	return parseCloudflareOperatorDisplay(body)
}

// parseCloudflareOperatorDisplay returns a safe display label and country
// code without retaining the public IP or raw operator metadata.
func parseCloudflareOperatorDisplay(body []byte) (string, string, error) {
	var payload struct {
		ASN     json.RawMessage `json:"asn"`
		Org     string          `json:"asOrganization"`
		Country string          `json:"country"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", "", err
	}
	asn, err := parseOperatorASN(payload.ASN)
	if err != nil {
		return "", "", err
	}
	name := strings.TrimSpace(payload.Org)
	if name == "" {
		name = "AS" + asn
	} else {
		name += " (AS" + asn + ")"
	}
	country := strings.ToUpper(strings.TrimSpace(payload.Country))
	if len(country) != 2 || country == "XX" || country == "T1" {
		country = ""
	}
	return name, country, nil
}

func fetchCloudflareASN(parent context.Context) (string, error) {
	asn, _, err := fetchCloudflareNetworkMetadata(parent)
	return asn, err
}

func fetchCloudflareNetworkMetadata(parent context.Context) (string, string, error) {
	ctx, cancel := context.WithTimeout(parent, operatorLookupTimeout)
	defer cancel()
	client := operatorHTTPClient()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://speed.cloudflare.com/meta", nil)
	if err != nil { return "", "", err }
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", "https://speed.cloudflare.com/")
	resp, err := client.Do(req)
	if err != nil { return "", "", err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK { return "", "", fmt.Errorf("Cloudflare metadata returned HTTP %d", resp.StatusCode) }
	body, err := io.ReadAll(io.LimitReader(resp.Body, operatorResponseLimit+1))
	if err != nil { return "", "", err }
	if len(body) > operatorResponseLimit { return "", "", fmt.Errorf("Cloudflare metadata response is too large") }
	var payload struct { ASN json.RawMessage `json:"asn"`; Country string `json:"country"` }
	if err := json.Unmarshal(body, &payload); err != nil { return "", "", err }
	asn, err := parseOperatorASN(payload.ASN)
	if err != nil { return "", "", err }
	country := strings.ToUpper(strings.TrimSpace(payload.Country))
	if len(country) != 2 || country == "XX" || country == "T1" { country = "" }
	return asn, country, nil
}

func fetchIPWhoASN(parent context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(parent, operatorLookupTimeout)
	defer cancel()
	client := operatorHTTPClient()
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipwho.is/?fields=connection", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ipwho.is returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, operatorResponseLimit+1))
	if err != nil {
		return "", err
	}
	if len(body) > operatorResponseLimit {
		return "", fmt.Errorf("ipwho.is response is too large")
	}
	var payload struct {
		Success    *bool `json:"success"`
		Connection struct {
			ASN json.RawMessage `json:"asn"`
		} `json:"connection"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", err
	}
	if payload.Success != nil && !*payload.Success {
		return "", fmt.Errorf("ipwho.is did not identify the network")
	}
	return parseOperatorASN(payload.Connection.ASN)
}

func parseOperatorASN(raw json.RawMessage) (string, error) {
	value := strings.TrimSpace(string(raw))
	if value == "" || value == "null" {
		return "", fmt.Errorf("operator metadata did not contain an ASN")
	}
	if value[0] == '"' {
		var decoded string
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return "", err
		}
		value = strings.TrimSpace(decoded)
	}
	value = strings.TrimPrefix(strings.ToUpper(value), "AS")
	n, err := strconv.ParseUint(value, 10, 32)
	if err != nil || n == 0 {
		return "", fmt.Errorf("operator metadata contained an invalid ASN")
	}
	return strconv.FormatUint(n, 10), nil
}

func operatorKeyFromASN(asn string) string {
	sum := sha256.Sum256([]byte("vista-warp-operator-v1:" + asn))
	return hex.EncodeToString(sum[:])
}


var lookupNetworkOperator = detectNetworkOperator

// cachedNetworkOperator reuses the operator lookup while Android reports the
// same physical network, like Arman's daemon-level operator cache. The key is
// an opaque digest; raw ASN and ISP details are never persisted.
func (d *Daemon) cachedNetworkOperator(ctx context.Context) (string, string, error) {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return detectNetworkOperator(ctx)
	}
	d.operatorCacheMu.Lock()
	defer d.operatorCacheMu.Unlock()
	if d.operatorCacheNetwork == identity && validNetworkIdentity(d.operatorCacheKey) {
		return d.operatorCacheKey, d.operatorCacheCountry, nil
	}
	key, country, err := lookupNetworkOperator(ctx)
	if err != nil {
		return "", "", err
	}
	if d.currentNetworkIdentity() != identity {
		return "", "", context.Canceled
	}
	d.operatorCacheNetwork = identity
	d.operatorCacheKey = key
	d.operatorCacheCountry = country
	return key, country, nil
}
