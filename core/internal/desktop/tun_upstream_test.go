package desktop

import (
	"net"
	"os"
	"slices"
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/portowner"
	"github.com/thisisvista/vista-vpn/core/internal/tunapi"
)

func TestTunProgramsAlwaysExcludeUpstreamAndAether(t *testing.T) {
	got := tunPrograms(
		[]config.TunProgram{{Name:"discord.exe", UDPOnly:true}, {Name:"aether.exe", UDPOnly:true}},
		"proxy.exe",
		"/opt/vista/aether.exe",
	)
	want := []tunapi.Program{{Name:"discord.exe", UDPOnly:true}, {Name:"aether.exe"}, {Name:"proxy.exe"}}
	if !slices.Equal(got,want) { t.Fatalf("got %+v, want %+v",got,want) }
}

func TestOnThisComputer(t *testing.T) {
	old := interfaceAddrs
	interfaceAddrs = func() ([]net.Addr,error) {
		return []net.Addr{&net.IPNet{IP:net.ParseIP("192.0.2.10"), Mask:net.CIDRMask(24,32)}},nil
	}
	t.Cleanup(func(){interfaceAddrs=old})
	for _, host := range []string{"localhost","127.0.0.1","0.0.0.0","192.0.2.10"} {
		if !onThisComputer(host) { t.Errorf("%s should be local",host) }
	}
	for _, host := range []string{"example.com","198.51.100.20","192.0.2.11"} {
		if onThisComputer(host) { t.Errorf("%s should not be local",host) }
	}
}

func TestUpstreamProgramFindsLocalListener(t *testing.T) {
	old := listenerOf
	listenerOf = func(port uint16)(string,error) {
		if port != 1080 { t.Fatalf("port %d",port) }
		return "/usr/bin/proxy-client",nil
	}
	t.Cleanup(func(){listenerOf=old})
	got,err:=upstreamProgram("127.0.0.1:1080")
	if err!=nil || got!="proxy-client" { t.Fatalf("got %q, %v",got,err) }
}

func TestUpstreamProgramIgnoresRemoteAndCoreListeners(t *testing.T) {
	old := listenerOf
	self,err:=os.Executable()
	if err!=nil { t.Fatal(err) }
	listenerOf = func(uint16)(string,error){return self,nil}
	t.Cleanup(func(){listenerOf=old})
	if got,err:=upstreamProgram("198.51.100.5:1080"); err!=nil || got!="" { t.Fatalf("remote: %q %v",got,err) }
	if got,err:=upstreamProgram("127.0.0.1:1080"); err!=nil || got!="" { t.Fatalf("self: %q %v",got,err) }
	if got,err:=upstreamProgram("not-an-address"); err!=nil || got!="" { t.Fatalf("invalid: %q %v",got,err) }
}

func TestCheckUpstreamExcludesLocalProxy(t *testing.T) {
	old := listenerOf
	listenerOf = func(port uint16) (string,error) {
		if port != 1080 { t.Fatalf("port %d",port) }
		return "/usr/bin/proxy-client",nil
	}
	t.Cleanup(func(){listenerOf=old})
	host := &fakeHost{upstream:"127.0.0.1:1080"}
	syncer := &tunSync{host:host}
	syncer.checkUpstream(true)
	if syncer.upstreamProgram != "proxy-client" { t.Fatalf("program %q",syncer.upstreamProgram) }
	if len(host.upstreamNotes)!=1 || host.upstreamNotes[0]!="proxy-client " { t.Fatalf("notes %v",host.upstreamNotes) }
}

func TestCheckUpstreamReportsUnidentifiedLocalProxy(t *testing.T) {
	old := listenerOf
	listenerOf = func(uint16)(string,error){return "",portowner.ErrNotFound}
	t.Cleanup(func(){listenerOf=old})
	host := &fakeHost{upstream:"127.0.0.1:1080"}
	syncer := &tunSync{host:host}
	syncer.checkUpstream(true)
	if syncer.upstreamProgram != "" { t.Fatalf("unexpected program %q",syncer.upstreamProgram) }
	if len(host.upstreamNotes)!=1 || host.upstreamNotes[0]!=" 127.0.0.1:1080" { t.Fatalf("notes %v",host.upstreamNotes) }
}
