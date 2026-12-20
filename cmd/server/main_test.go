package main

import (
	"net"
	"strings"
	"testing"

	"github.com/geekgonecrazy/courier/config"
)

func TestListenAllBindsEveryAddress(t *testing.T) {
	// Two addresses: both are bound, in order.
	listeners, err := listenAll(config.AddressList{"127.0.0.1:0", "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("listenAll: %v", err)
	}
	defer func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	}()
	if len(listeners) != 2 {
		t.Fatalf("got %d listeners, want 2", len(listeners))
	}
	for _, l := range listeners {
		if _, port, _ := net.SplitHostPort(l.Addr().String()); port == "" || port == "0" {
			t.Errorf("listener on %s is not bound to a port", l.Addr())
		}
	}
}

func TestListenAllReportsTheAddressThatFailed(t *testing.T) {
	// The usual single address keeps working.
	listeners, err := listenAll(config.AddressList{"127.0.0.1:0"})
	if err != nil || len(listeners) != 1 {
		t.Fatalf("listenAll with one address = %v, %d listeners", err, len(listeners))
	}
	taken := listeners[0].Addr().String() // a port that is certainly in use

	// A second address that cannot be bound: the error names it, and the
	// address bound before it is released again.
	_, err = listenAll(config.AddressList{"127.0.0.1:0", taken})
	if err == nil || !strings.Contains(err.Error(), taken) || !strings.Contains(err.Error(), "address already in use") {
		t.Fatalf("listenAll with a taken port = %v, want an error naming %s", err, taken)
	}
	again, err := listenAll(config.AddressList{"127.0.0.1:0", "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("the listener bound before the failure was not released: %v", err)
	}
	for _, l := range append(again, listeners...) {
		_ = l.Close()
	}

	// An address without a port is refused with the system's own reason.
	if _, err := listenAll(config.AddressList{"127.0.0.1"}); err == nil || !strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("listenAll with a portless address = %v", err)
	}
}
