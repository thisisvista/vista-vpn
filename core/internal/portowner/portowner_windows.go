//go:build windows

package portowner

import (
	"encoding/binary"
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/thisisvista/vista-vpn/core/internal/tunapi"
)

var (
	iphlpapi = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetExtendedTcpTable = iphlpapi.NewProc("GetExtendedTcpTable")
)

const tcpTableOwnerPidListener = 3

type tcpRow struct { state, localAddr, localPort, remoteAddr, remotePort, pid uint32 }
type tcp6Row struct {
	localAddr [16]byte
	localScope uint32
	localPort uint32
	remoteAddr [16]byte
	remoteScope uint32
	remotePort uint32
	state uint32
	pid uint32
}

func listeners(family uint32) ([]byte, error) {
	if err := procGetExtendedTcpTable.Find(); err != nil { return nil, err }
	size := uint32(0)
	for range 8 {
		var buf []byte
		var p uintptr
		if size > 0 { buf = make([]byte, size); p = uintptr(unsafe.Pointer(&buf[0])) }
		r, _, _ := procGetExtendedTcpTable.Call(p, uintptr(unsafe.Pointer(&size)), 0, uintptr(family), tcpTableOwnerPidListener, 0)
		switch windows.Errno(r) {
		case 0:
			if buf == nil { return nil, nil }
			return buf, nil
		case windows.ERROR_INSUFFICIENT_BUFFER:
			continue
		default:
			return nil, os.NewSyscallError("GetExtendedTcpTable", windows.Errno(r))
		}
	}
	return nil, errors.New("GetExtendedTcpTable: the table kept growing")
}

func port(dword uint32) uint16 {
	b := (*[4]byte)(unsafe.Pointer(&dword))
	return binary.BigEndian.Uint16(b[:2])
}

func listener(want uint16) (string, error) {
	for _, family := range []uint32{windows.AF_INET, windows.AF_INET6} {
		buf, err := listeners(family)
		if err != nil { return "", err }
		if len(buf) < 4 { continue }
		n := int(binary.LittleEndian.Uint32(buf))
		var pid uint32
		if family == windows.AF_INET {
			rows := unsafe.Slice((*tcpRow)(unsafe.Pointer(&buf[4])), n)
			for _, r := range rows { if port(r.localPort) == want { pid = r.pid; break } }
		} else {
			rows := unsafe.Slice((*tcp6Row)(unsafe.Pointer(&buf[4])), n)
			for _, r := range rows { if port(r.localPort) == want { pid = r.pid; break } }
		}
		if pid != 0 && pid != 4 { return tunapi.ProcessPath(pid) }
	}
	return "", ErrNotFound
}
