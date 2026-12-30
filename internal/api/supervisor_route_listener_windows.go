//go:build windows

package api

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	tcpTableOwnerPIDListener = 3 // TCP_TABLE_OWNER_PID_LISTENER
	tcpStateListen           = 2 // MIB_TCP_STATE_LISTEN
	tcpListenerTableHeader   = 4 // DWORD dwNumEntries
	tcp4ListenerRowBytes     = 24
	tcp6ListenerRowBytes     = 56

	// Match the existing Windows connected-peer table budget. The diagnostic
	// refuses an observation that exceeds this per-family allocation.
	tcpListenerTableMaxBytes = 16 << 20
)

var getExtendedTCPListenerTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// ObserveOriginalIPv4LoopbackListenerPID observes one pair of native listener
// tables. A zero PID is a complete observation without one unambiguous exact
// 127.0.0.1 listener. Either family can supply refusal evidence.
func ObserveOriginalIPv4LoopbackListenerPID(ctx context.Context, port uint16) (uint32, error) {
	return observeWindowsIPv4LoopbackListenerPID(ctx, port, readWindowsTCPListenerTable)
}

type tcpListenerTableReader func(family uint32, table []byte, size *uint32) error

func observeWindowsIPv4LoopbackListenerPID(ctx context.Context, port uint16, read tcpListenerTableReader) (uint32, error) {
	if ctx == nil || port == 0 {
		return 0, errors.New("TCP listener observation requires a context and port")
	}
	if _, finite := ctx.Deadline(); !finite {
		return 0, errors.New("TCP listener observation requires a deadline")
	}
	v4, err := readTCPListenerTable(ctx, windows.AF_INET, read)
	if err != nil {
		return 0, fmt.Errorf("observe Windows IPv4 TCP listeners: %w", err)
	}
	v6, err := readTCPListenerTable(ctx, windows.AF_INET6, read)
	if err != nil {
		return 0, fmt.Errorf("observe Windows IPv6 TCP listeners: %w", err)
	}
	pid, err := originalIPv4LoopbackListenerPID(v4, v6, port)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return pid, err
}

func readWindowsTCPListenerTable(family uint32, table []byte, size *uint32) error {
	if err := getExtendedTCPListenerTable.Find(); err != nil {
		return err
	}
	status, _, _ := getExtendedTCPListenerTable.Call(uintptr(unsafe.Pointer(unsafe.SliceData(table))), uintptr(unsafe.Pointer(size)), 0, uintptr(family), tcpTableOwnerPIDListener, 0)
	runtime.KeepAlive(table)
	if status != 0 {
		return windows.Errno(status)
	}
	return nil
}

func readTCPListenerTable(ctx context.Context, family uint32, read tcpListenerTableReader) ([]byte, error) {
	var table []byte
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		size := uint32(len(table))
		err := read(family, table, &size)
		if cause := ctx.Err(); cause != nil {
			return nil, cause
		}
		switch {
		case err == nil:
			if size < tcpListenerTableHeader || size > uint32(len(table)) {
				return nil, errors.New("invalid Windows TCP listener table length")
			}
			return table[:size], nil
		case errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER):
			if size < tcpListenerTableHeader || size <= uint32(len(table)) || size > tcpListenerTableMaxBytes {
				return nil, errors.New("invalid Windows TCP listener table size request")
			}
			// Capacity grows geometrically under listener churn, capped by the
			// fixed observation budget and the caller's existing deadline.
			capacity := min(tcpListenerTableMaxBytes, max(int(size), 2*len(table)))
			table = make([]byte, capacity)
		default:
			return nil, err
		}
	}
}

func tcpListenerRows(table []byte, rowBytes int) ([]byte, error) {
	if len(table) < tcpListenerTableHeader {
		return nil, errors.New("missing Windows TCP listener table header")
	}
	count := binary.LittleEndian.Uint32(table)
	if uint64(count) > uint64((len(table)-tcpListenerTableHeader)/rowBytes) {
		return nil, errors.New("truncated Windows TCP listener table rows")
	}
	return table[tcpListenerTableHeader : tcpListenerTableHeader+int(count)*rowBytes], nil
}

func originalIPv4LoopbackListenerPID(ipv4, ipv6 []byte, port uint16) (uint32, error) {
	v4rows, err := tcpListenerRows(ipv4, tcp4ListenerRowBytes)
	if err != nil {
		return 0, err
	}
	v6rows, err := tcpListenerRows(ipv6, tcp6ListenerRowBytes)
	if err != nil {
		return 0, err
	}
	var pid uint32
	ambiguous := false
	for offset := 0; offset < len(v4rows); offset += tcp4ListenerRowBytes {
		// MIB_TCPROW_OWNER_PID: state, local IPv4, local port, remote
		// IPv4, remote port and owner PID. Ports are in network byte order.
		row := v4rows[offset : offset+tcp4ListenerRowBytes]
		if binary.LittleEndian.Uint32(row[0:4]) != tcpStateListen {
			return 0, errors.New("non-listener in Windows IPv4 TCP listener table")
		}
		if binary.BigEndian.Uint16(row[8:10]) != port {
			continue
		}
		switch [4]byte(row[4:8]) {
		case [4]byte{}:
			ambiguous = true
		case [4]byte{127, 0, 0, 1}:
			owner := binary.LittleEndian.Uint32(row[20:24])
			ambiguous = ambiguous || pid != 0 || owner == 0
			pid = owner
		}
	}
	for offset := 0; offset < len(v6rows); offset += tcp6ListenerRowBytes {
		// MIB_TCP6ROW_OWNER_PID: local address and scope, local port,
		// remote address and scope, remote port, state and owner PID.
		row := v6rows[offset : offset+tcp6ListenerRowBytes]
		if binary.LittleEndian.Uint32(row[48:52]) != tcpStateListen {
			return 0, errors.New("non-listener in Windows IPv6 TCP listener table")
		}
		if binary.BigEndian.Uint16(row[20:22]) != port {
			continue
		}
		address := netip.AddrFrom16([16]byte(row[0:16]))
		unmapped := address.Unmap()
		if address.IsUnspecified() || (address.Is4In6() && (unmapped.IsUnspecified() || unmapped.IsLoopback())) {
			ambiguous = true
		}
	}
	if ambiguous {
		return 0, nil
	}
	return pid, nil
}
