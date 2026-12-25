package service

import (
	"log/slog"
	"reflect"
	"testing"
)

func TestServicesDoNotExportShutdownHooksToWails(t *testing.T) {
	services := []any{
		(*AppService)(nil),
		(*InstanceService)(nil),
		(*DataService)(nil),
		(*BrowserService)(nil),
		(*BookmarkService)(nil),
		(*SyncService)(nil),
		(*ProxyService)(nil),
	}
	for _, svc := range services {
		rt := reflect.TypeOf(svc)
		for _, forbidden := range []string{"ServiceShutdown", "Shutdown"} {
			if _, ok := rt.MethodByName(forbidden); ok {
				t.Errorf("%s must not export %s (would trigger Wails auto-shutdown or leak RPC binding)", rt, forbidden)
			}
		}
	}
}

func TestShutdownServicesHandlesEmptyAndPartialTargets(t *testing.T) {
	if err := ShutdownServices(slog.Default(), ShutdownTargets{}); err != nil {
		t.Fatalf("empty ShutdownServices returned error: %v", err)
	}
	if err := ShutdownServices(nil, ShutdownTargets{App: &AppService{}}); err != nil {
		t.Fatalf("partial ShutdownServices with nil logger returned error: %v", err)
	}
}
