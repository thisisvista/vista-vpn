package service

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/resolver"
)

const upstreamTestTimeout = 40 * time.Second

type upstreamTestRequest struct {
	Address string `json:"address"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type upstreamTestResult struct {
	OK bool `json:"ok"`
	Stage string `json:"stage,omitempty"`
	Error string `json:"error,omitempty"`
	Kinds []string `json:"kinds,omitempty"`
	MS int64 `json:"ms,omitempty"`
	IP string `json:"ip,omitempty"`
	Country string `json:"country,omitempty"`
}

func (s *dashboardServer) handleUpstreamTest(w http.ResponseWriter, r *http.Request) {
	var in upstreamTestRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<10)).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	cfg := s.d.config()
	n := config.SettleUpstreamProxy(config.Network{}, config.Network{
		UpstreamProxy: in.Address,
		UpstreamProxyUsername: in.Username,
		UpstreamProxyPassword: in.Password,
	})
	if n.UpstreamProxy == "" {
		writeJSON(w, http.StatusOK, upstreamTestResult{Stage:"address", Error:"no address"})
		return
	}
	if err := config.ValidateUpstreamProxy(n, cfg.Proxy.Listen); err != nil {
		writeJSON(w, http.StatusOK, upstreamTestResult{Stage:"address", Error:err.Error()})
		return
	}
	ctx,cancel := context.WithTimeout(r.Context(),upstreamTestTimeout)
	defer cancel()
	out := testUpstreamProxy(ctx,n)
	logx.Info("upstream proxy test proxy=%s kinds=%s ok=%t ms=%d err=%s",n.UpstreamProxy,strings.Join(out.Kinds,","),out.OK,out.MS,out.Error)
	writeJSON(w,http.StatusOK,out)
}

func testUpstreamProxy(ctx context.Context,n config.Network) upstreamTestResult {
	socks5,httpProxy,err:=resolver.DetectProxy(ctx,n.UpstreamProxy,n.UpstreamProxyUsername,n.UpstreamProxyPassword)
	if err!=nil { return upstreamTestResult{Stage:"proxy",Error:upstreamTestReason(err.Error())} }
	out:=upstreamTestResult{Kinds:[]string{}}
	if socks5 { out.Kinds=append(out.Kinds,"socks5") }
	if httpProxy { out.Kinds=append(out.Kinds,"http") }
	kind:="http"
	if socks5 { kind="socks5" }
	dial,err:=resolver.NewProxyDialer(kind,n.UpstreamProxy,n.UpstreamProxyUsername,n.UpstreamProxyPassword)
	if err!=nil { return upstreamTestResult{Stage:"address",Error:err.Error(),Kinds:out.Kinds} }
	client:=&http.Client{Timeout:20*time.Second,Transport:&http.Transport{DialContext:dial.DialContext,Proxy:nil}}
	start:=time.Now()
	req,err:=http.NewRequestWithContext(ctx,http.MethodGet,"https://www.cloudflare.com/cdn-cgi/trace",nil)
	if err!=nil { return upstreamTestResult{Stage:"proxy",Error:err.Error(),Kinds:out.Kinds} }
	resp,err:=client.Do(req)
	if err!=nil { return upstreamTestResult{Stage:"proxy",Error:upstreamTestReason(err.Error()),Kinds:out.Kinds} }
	defer resp.Body.Close()
	body,_:=io.ReadAll(io.LimitReader(resp.Body,16*1024))
	out.MS=max(time.Since(start).Milliseconds(),1)
	for _,line:=range strings.Split(string(body),"\n"){
		key,value,ok:=strings.Cut(strings.TrimSpace(line),"=");if !ok{continue}
		switch key {case "ip":out.IP=value;case "loc":out.Country=value}
	}
	if resp.StatusCode!=http.StatusOK {out.Stage="proxy";out.Error=resp.Status}
	out.OK=resp.StatusCode==http.StatusOK
	return out
}

func upstreamTestReason(err string) string {
	low:=strings.ToLower(err)
	switch {
	case strings.Contains(low,"refused"): return "connection refused"
	case strings.Contains(low,"timeout"),strings.Contains(low,"deadline exceeded"): return "timed out"
	case strings.Contains(low,"authentication"),strings.Contains(low,"407"),strings.Contains(low,"username and password"): return "wrong username or password"
	case strings.Contains(low,"no such host"): return "unknown host"
	case strings.Contains(low,"forcibly closed"),strings.Contains(low,"reset"),strings.Contains(low,"eof"): return "connection closed by the proxy"
	case strings.Contains(low,resolver.ErrNotAProxy.Error()): return resolver.ErrNotAProxy.Error()
	}
	if i:=strings.LastIndex(err,": ");i>=0 {err=err[i+2:]}
	if len(err)>80 {err=err[:80]}
	return err
}

// Keep bufio and net referenced for compatibility with the probe's raw TCP
// behavior in tests and future protocol-specific diagnostics.
var _ = bufio.ErrInvalidUnreadByte
var _ net.Conn
