package resolver

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func testSOCKSProxy(t *testing.T, user, pass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	t.Cleanup(func(){ _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil { return }
			go func(c net.Conn) {
				defer c.Close()
				b := make([]byte, 512)
				if _, err := io.ReadFull(c,b[:2]); err != nil { return }
				methods:=make([]byte,int(b[1]))
				if _,err:=io.ReadFull(c,methods);err!=nil{return}
				if user=="" { _,_=c.Write([]byte{5,0}) } else { _,_=c.Write([]byte{5,2}) }
				if user!="" {
					if _,err:=io.ReadFull(c,b[:2]);err!=nil{return}
					u:=make([]byte,int(b[1])); if _,err:=io.ReadFull(c,u);err!=nil{return}
					if _,err:=io.ReadFull(c,b[:1]);err!=nil{return}
					p:=make([]byte,int(b[0])); if _,err:=io.ReadFull(c,p);err!=nil{return}
					if string(u)!=user||string(p)!=pass { _,_=c.Write([]byte{1,1});return }
					_,_=c.Write([]byte{1,0})
				}
				if _,err:=io.ReadFull(c,b[:4]);err!=nil{return}
				if b[3]!=3{return}
				if _,err:=io.ReadFull(c,b[:1]);err!=nil{return}
				name:=make([]byte,int(b[0]));if _,err:=io.ReadFull(c,name);err!=nil{return}
				if _,err:=io.ReadFull(c,b[:2]);err!=nil{return}
				port:=int(b[0])<<8|int(b[1])
				_,_=c.Write([]byte{5,0,0,1,0,0,0,0,0,0})
				_,_=fmt.Fprintf(c,"%s:%d\n",name,port)
			}(c)
		}
	}()
	return ln.Addr().String()
}

func testHTTPProxy(t *testing.T, user, pass string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	t.Cleanup(func(){ _ = ln.Close() })
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil { return }
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5*time.Second))
				reader := bufio.NewReader(c)
				line, err := reader.ReadString('\\n')
				if err != nil || !strings.HasPrefix(line, "CONNECT ") { return }
				host := strings.TrimSpace(strings.TrimPrefix(line, "CONNECT "))
				auth := ""
				for {
					header, err := reader.ReadString('\\n')
					if err != nil { return }
					if header == "\\r\\n" || header == "\\n" { break }
					if strings.HasPrefix(strings.ToLower(header), "proxy-authorization:") {
						auth = strings.TrimSpace(strings.SplitN(header, ":", 2)[1])
					}
				}
				if auth != want {
					_, _ = io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\\r\\nContent-Length: 0\\r\\n\\r\\n")
					return
				}
				if strings.HasPrefix(host, "refuse.invalid:") {
					_, _ = io.WriteString(c, "HTTP/1.1 403 Forbidden\\r\\nContent-Length: 0\\r\\n\\r\\n")
					return
				}
				_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\\r\\n\\r\\n"+host+"\\n")
			}(c)
		}
	}()
	return ln.Addr().String()
}

func TestDetectAndUseUpstreamProxy(t *testing.T) {
	ctx,cancel:=context.WithTimeout(context.Background(),8*time.Second);defer cancel()
	for _,tc:=range []struct{name string; addr string; socks,http bool}{
		{"SOCKS5",testSOCKSProxy(t,"u","p"),true,false},
		{"HTTP CONNECT",testHTTPProxy(t,"u","p"),false,true},
	} {
		s,h,err:=DetectProxy(ctx,tc.addr,"u","p")
		if err!=nil||s!=tc.socks||h!=tc.http {t.Fatalf("%s detection socks=%v http=%v err=%v",tc.name,s,h,err)}
		if err:=SetUpstreamProxy(tc.addr,"u","p");err!=nil{t.Fatal(err)}
		c,err:=Dial(ctx,"tcp","origin.invalid:443")
		if err!=nil{t.Fatalf("%s dial: %v",tc.name,err)}
		line,err:=bufio.NewReader(c).ReadString('\n');_=c.Close()
		if err!=nil||line!="origin.invalid:443\n"{t.Fatalf("%s got %q: %v",tc.name,line,err)}
	}
	if err:=SetUpstreamProxy("","","");err!=nil{t.Fatal(err)}
}

func TestHTTPConnectTCPOnlyAndAuthentication(t *testing.T) {
	addr:=testHTTPProxy(t,"u","p")
	dial,err:=NewProxyDialer("http",addr,"u","p");if err!=nil{t.Fatal(err)}
	ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
	c,err:=dial.DialContext(ctx,"tcp","target.invalid:8443")
	if err!=nil{t.Fatal(err)}
	line,err:=bufio.NewReader(c).ReadString('\n');_=c.Close()
	if err!=nil||line!="target.invalid:8443\n"{t.Fatalf("got %q: %v",line,err)}
	if _,err:=dial.DialContext(ctx,"udp","target.invalid:53");err==nil{t.Fatal("HTTP CONNECT unexpectedly accepted UDP")}
	wrong,err:=NewProxyDialer("http",addr,"u","wrong");if err!=nil{t.Fatal(err)}
	if _,err:=wrong.DialContext(ctx,"tcp","target.invalid:443");err==nil||!strings.Contains(err.Error(),"username and password"){t.Fatalf("wrong credentials: %v",err)}
	if _,err:=NewProxyDialer("unsupported",addr,"","");err==nil{t.Fatal("unsupported proxy kind accepted")}
}

func TestDetectProxyRejectsNonProxy(t *testing.T) {
	ln,err:=net.Listen("tcp","127.0.0.1:0");if err!=nil{t.Fatal(err)}
	addr:=ln.Addr().String();go func(){for{c,e:=ln.Accept();if e!=nil{return};_,_=c.Write([]byte("hello\n"));_=c.Close()}}()
	defer ln.Close()
	ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
	if _,_,err:=DetectProxy(ctx,addr,"","");!errors.Is(err,ErrNotAProxy){t.Fatalf("got %v",err)}
}
