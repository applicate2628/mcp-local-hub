//go:build windows

package api

import (
	"context"
	"encoding/binary"
	"errors"
	"net/netip"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func routeListenerTableFixture(rows ...[]byte) []byte {
	table := make([]byte, 4)
	binary.LittleEndian.PutUint32(table, uint32(len(rows)))
	for _, row := range rows {
		table = append(table, row...)
	}
	return table
}

func routeTCP4ListenerFixture(address string, port uint16, owner uint32) []byte {
	row := make([]byte, 24)
	binary.LittleEndian.PutUint32(row[0:4], 2)
	ip := netip.MustParseAddr(address).As4()
	copy(row[4:], ip[:])
	binary.BigEndian.PutUint16(row[8:10], port)
	row[10], row[11] = 0xaf, 0x1f // upper DWORD bytes do not describe the port
	binary.LittleEndian.PutUint32(row[20:24], owner)
	return row
}

func routeTCP6ListenerFixture(address string, port uint16) []byte {
	row := make([]byte, 56)
	ip := netip.MustParseAddr(address).As16()
	copy(row, ip[:])
	binary.LittleEndian.PutUint32(row[16:20], 4)
	binary.BigEndian.PutUint16(row[20:22], port)
	binary.LittleEndian.PutUint32(row[48:52], 2)
	binary.LittleEndian.PutUint32(row[52:56], 100)
	return row
}

func TestWindowsRouteListenerTableProjection(t *testing.T) {
	const port uint16 = 9137
	exact := routeTCP4ListenerFixture("127.0.0.1", port, 77)
	wrongState := slices.Clone(exact)
	wrongState[0] = 5
	truncated := routeListenerTableFixture(exact, exact)
	truncated = truncated[:len(truncated)-1]
	for _, tc := range []struct {
		name       string
		ipv4, ipv6 []byte
		want       uint32
		wantError  bool
	}{
		{name: "empty", ipv4: routeListenerTableFixture(), ipv6: routeListenerTableFixture()},
		{name: "exact", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture(), want: 77},
		{name: "different port", ipv4: routeListenerTableFixture(routeTCP4ListenerFixture("127.0.0.1", port+1, 77)), ipv6: routeListenerTableFixture()},
		{name: "unrelated IPv4 and IPv6", ipv4: routeListenerTableFixture(exact, routeTCP4ListenerFixture("127.0.0.2", port, 100)), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::1", port)), want: 77},
		{name: "IPv4 wildcard", ipv4: routeListenerTableFixture(exact, routeTCP4ListenerFixture("0.0.0.0", port, 100)), ipv6: routeListenerTableFixture()},
		{name: "IPv6 wildcard", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::", port))},
		{name: "mapped loopback", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::ffff:7f00:1", port))},
		{name: "mapped wildcard", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::ffff:0.0.0.0", port))},
		{name: "mapped only", ipv4: routeListenerTableFixture(), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::ffff:127.0.0.1", port))},
		{name: "unrelated mapped port", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture(routeTCP6ListenerFixture("::ffff:127.0.0.1", port+1)), want: 77},
		{name: "duplicate", ipv4: routeListenerTableFixture(exact, exact), ipv6: routeListenerTableFixture()},
		{name: "conflicting owners", ipv4: routeListenerTableFixture(exact, routeTCP4ListenerFixture("127.0.0.1", port, 100)), ipv6: routeListenerTableFixture()},
		{name: "missing owner", ipv4: routeListenerTableFixture(routeTCP4ListenerFixture("127.0.0.1", port, 0)), ipv6: routeListenerTableFixture()},
		{name: "wrong state", ipv4: routeListenerTableFixture(wrongState), ipv6: routeListenerTableFixture(), wantError: true},
		{name: "truncated IPv4 rows", ipv4: truncated, ipv6: routeListenerTableFixture(), wantError: true},
		{name: "truncated IPv6 header", ipv4: routeListenerTableFixture(exact), ipv6: []byte{0, 0, 0}, wantError: true},
		{name: "truncated IPv6 rows", ipv4: routeListenerTableFixture(exact), ipv6: routeListenerTableFixture([]byte{0}), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := originalIPv4LoopbackListenerPID(tc.ipv4, tc.ipv6, port)
			if got != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("PID=%d, err=%v; want PID=%d, error=%t", got, err, tc.want, tc.wantError)
			}
		})
	}
}

func TestObserveWindowsRouteListenerTableAcquisition(t *testing.T) {
	const port uint16 = 9137
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ipv4 := routeListenerTableFixture(routeTCP4ListenerFixture("127.0.0.1", port, 77))
	ipv6 := routeListenerTableFixture()
	for _, tc := range []struct {
		name      string
		ipv6Error error
		want      uint32
	}{{"complete", nil, 77}, {"unavailable IPv6", windows.ERROR_ACCESS_DENIED, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []uint32
			probe := func(family uint32, table []byte, size *uint32) error {
				calls = append(calls, family)
				frame := ipv4
				if family == windows.AF_INET6 {
					if tc.ipv6Error != nil {
						return tc.ipv6Error
					}
					frame = ipv6
				}
				want := len(frame)
				if len(calls) == 1 {
					want = 4 // model the listener table growing between sizing and read
				}
				if len(table) < want {
					*size = uint32(want)
					return windows.ERROR_INSUFFICIENT_BUFFER
				}
				copy(table, frame)
				return nil
			}
			got, err := observeWindowsIPv4LoopbackListenerPID(ctx, port, probe)
			if got != tc.want || !errors.Is(err, tc.ipv6Error) {
				t.Errorf("PID=%d, err=%v; want PID=%d, err=%v", got, err, tc.want, tc.ipv6Error)
			}
			wantCalls := []uint32{windows.AF_INET, windows.AF_INET, windows.AF_INET, windows.AF_INET6}
			if tc.ipv6Error == nil {
				wantCalls = append(wantCalls, windows.AF_INET6)
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("address family calls %v, want %v", calls, wantCalls)
			}
		})
	}
}

func TestWindowsRouteListenerTableRefusesUnusableReads(t *testing.T) {
	for _, tc := range []struct {
		name string
		read tcpListenerTableReader
	}{
		{"oversized request", func(_ uint32, _ []byte, size *uint32) error {
			*size = tcpListenerTableMaxBytes + 1
			return windows.ERROR_INSUFFICIENT_BUFFER
		}},
		{"nonincreasing request", func(_ uint32, _ []byte, size *uint32) error {
			*size = 4
			return windows.ERROR_INSUFFICIENT_BUFFER
		}},
		{"successful read exceeded buffer", func(_ uint32, table []byte, size *uint32) error {
			*size = 4
			if len(table) == 0 {
				return windows.ERROR_INSUFFICIENT_BUFFER
			}
			*size = 5
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if got, err := readTCPListenerTable(ctx, windows.AF_INET, tc.read); got != nil || err == nil {
				t.Errorf("unusable read returned %v, %v", got, err)
			}
		})
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	if got, err := readTCPListenerTable(ctx, windows.AF_INET, func(_ uint32, _ []byte, size *uint32) error {
		cancel()
		*size = 4
		return windows.ERROR_INSUFFICIENT_BUFFER
	}); got != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("canceled read returned %v, %v", got, err)
	}
}
