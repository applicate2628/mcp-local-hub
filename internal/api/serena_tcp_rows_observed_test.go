package api

import (
	"strings"
	"testing"
)

func TestOriginalTCPRowsKeepsFullPeerAndRejectsDegradation(t *testing.T) {
	header := "Active Connections\n\nProto Local Address Foreign Address State PID\n"
	valid := header + "TCP 127.0.0.1:1234 0.0.0.0:0 LISTENING 7\nTCP 127.0.0.1:1234 127.0.0.1:5678 ESTABLISHED 7\nTCP [::ffff:127.0.0.1]:9999 [::]:0 LISTENING 8\n"
	rows, err := parseOriginalLoopbackTCPRows([]byte(valid))
	if err != nil || len(rows) != 2 || rows[1].RemotePort != 5678 || rows[1].PID != 7 {
		t.Fatal(rows, err)
	}
	for _, bad := range []string{
		"", "garbage", strings.Replace(valid, " 7", " 0", 1),
		header + "TCP 127.0.0.1:1234 127.0.0.1:5678 ESTABLISHED x\n",
		header + "TCP 127.0.0.1:1234 127.0.0.1:5678 UNKNOWN 7\n",
		header + "TCP 127.0.0.1:1234 invalid ESTABLISHED 7\n",
		valid + "TCP 127.0.0.1:1234 0.0.0.0:0 LISTENING 8\n",
	} {
		if _, err := parseOriginalLoopbackTCPRows([]byte(bad)); err == nil {
			t.Fatal("degraded frame admitted")
		}
	}
	if rows, err := parseOriginalLoopbackTCPRows([]byte(header)); err != nil || rows == nil || len(rows) != 0 {
		t.Fatal("completed empty frame lost", err)
	}
}

func TestOriginalTCPRowsParsesWindowsIPv6Scope(t *testing.T) {
	const header = "Proto Local Address Foreign Address State PID\n"
	const loopback = "TCP 127.0.0.1:1234 0.0.0.0:0 LISTENING 7\n"
	const wildcard = "TCP [::]:4321 [::]:0 LISTENING 8\n"
	// The scoped connections are outside the IPv4 ownership query, but
	// their endpoints must parse before the frame can qualify either listener.
	frame := header +
		"TCP [fe80::1%12]:1500 [fe80::2%12]:443 ESTABLISHED 9\n" +
		"TCP [fec0::1%34]:1501 [fec0::2%0]:443 ESTABLISHED 9\n" +
		"TCP [fe80::1%0]:1502 [fe80::2%12]:443 SYN_SENT 9\n" +
		loopback + wildcard
	rows, err := parseOriginalLoopbackTCPRows([]byte(frame))
	if err != nil || len(rows) != 2 || rows[0] != (OriginalLoopbackTCPRowV1{"LISTENING", "127.0.0.1", 1234, "0.0.0.0", 0, 7}) ||
		rows[1] != (OriginalLoopbackTCPRowV1{"LISTENING", "::", 4321, "::", 0, 8}) {
		t.Fatal("scoped Windows IPv6 rows changed loopback or wildcard evidence", err)
	}
	host, port, err := parseOriginalTCPEndpoint("[FE80::aB%12]:1500")
	if err != nil || host != "FE80::aB%12" || port != 1500 {
		t.Fatal("scoped endpoint lost its original IPv6 spelling", err)
	}
	for _, endpoint := range []string{
		"[fe80::1%]:1500", "[fe80::1%1%2]:1500", "[fe80::1%ethernet]:1500",
		"[fe80::1%4294967296]:1500", "[::%1]:1500", "[::ffff:127.0.0.1%1]:1500",
		"127.0.0.1%1:1500", "[2001:db8::1%1]:1500", "[fe80::1%1]:65536",
	} {
		raw := []byte(header + loopback + "TCP " + endpoint + " [::]:0 CLOSED 9\n")
		if _, err := parseOriginalLoopbackTCPRows(raw); err == nil {
			t.Errorf("accepted malformed scoped endpoint %q on a filtered row", endpoint)
		}
	}
}
