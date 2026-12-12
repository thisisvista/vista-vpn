package service

import (
 "context"
 "crypto/sha256"
 "encoding/hex"
 "encoding/json"
 "fmt"
 "net/http"
 "strconv"
 "strings"
 "time"
 "github.com/thisisvista/vista-vpn/core/internal/egress"
)

// detectNetworkOperatorKey reads ASN metadata over the direct physical route
// and returns only a one-way digest; raw ASN and public IP are never persisted.
func detectNetworkOperatorKey(parent context.Context) (string,error) {
 ctx,cancel:=context.WithTimeout(parent,2500*time.Millisecond); defer cancel()
 transport:=&http.Transport{DialContext:egress.ClientDialer(2*time.Second).DialContext,ForceAttemptHTTP2:true}; defer transport.CloseIdleConnections()
 client:=&http.Client{Transport:transport,Timeout:2500*time.Millisecond}
 req,err:=http.NewRequestWithContext(ctx,http.MethodGet,"https://speed.cloudflare.com/meta",nil); if err!=nil{return "",err}
 req.Header.Set("Accept","application/json"); req.Header.Set("Referer","https://speed.cloudflare.com/")
 resp,err:=client.Do(req); if err!=nil{return "",err}; defer resp.Body.Close()
 if resp.StatusCode!=http.StatusOK{return "",fmt.Errorf("operator metadata returned HTTP %d",resp.StatusCode)}
 var payload struct{ ASN json.RawMessage `json:"asn"` }
 if err:=json.NewDecoder(resp.Body).Decode(&payload);err!=nil{return "",err}
 asn:=strings.TrimSpace(strings.Trim(string(payload.ASN),`"`))
 if _,err:=strconv.ParseUint(asn,10,32);err!=nil||asn==""||asn=="0"{return "",fmt.Errorf("operator metadata did not contain a valid ASN")}
 return operatorKeyFromASN(asn), nil
}

func operatorKeyFromASN(asn string) string {
 sum := sha256.Sum256([]byte("vista-warp-operator-v1:" + asn))
 return hex.EncodeToString(sum[:])
}
