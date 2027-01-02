//go:build windows

package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

const trailPackageTestRow = `{"id":"trail","name":"Trail MCP","kind":"project-provider","service":"trail","package":{"manager":"npm","name":"@trailhq/trail-code","bin":"trail","channel":"latest"}}`

func TestTrailProjectProviderSelection(t *testing.T) {
	const firstEndpoint = "https://catalog.example.test/releases/trail.json"
	const approvedBody = `{"schema_version":"3","entries":[` + trailPackageTestRow + `]}`
	stop := errors.New("fixture stopped before resource acquisition")
	for _, tc := range []struct {
		name         string
		secondURL    string
		secondBody   string
		intent       projectProviderPackageIntent
		foreignAPI   bool
		foreignScope bool
		wantReads    int
		wantPrepare  bool
	}{
		{name: "same endpoint and tuple", secondBody: strings.Replace(approvedBody, "Trail MCP", "Trail Description", 1), intent: projectProviderPrepareMissing, wantReads: 2, wantPrepare: true},
		{name: "endpoint changes only", secondURL: "https://catalog.example.test/releases/other.json", intent: projectProviderPrepareMissing, wantReads: 2},
		{name: "provider disappears", secondBody: `{"schema_version":"3","entries":[]}`, intent: projectProviderPrepareMissing, wantReads: 2},
		{name: "provider tuple changes", secondBody: strings.Replace(approvedBody, "@trailhq/trail-code", "@example.test/trail-code", 1), intent: projectProviderPrepareMissing, wantReads: 2},
		{name: "wrong intent", intent: projectProviderObserveInstalled, wantReads: 1},
		{name: "another caller", intent: projectProviderPrepareMissing, foreignScope: true, wantReads: 1},
		{name: "another owner", intent: projectProviderPrepareMissing, foreignAPI: true, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			api := NewAPI()
			custody := &api.stdioBridgeAdmissions
			reads := 0
			atBoundary := make(chan *globalProjectProviderRun, 1)
			api.projectProviderPackageComposition = &projectProviderPackageComposition{
				catalogClient: &http.Client{
					CheckRedirect: rejectUnsafeMarketplaceRedirect,
					Transport: healthProbeRoundTripper(func(req *http.Request) (*http.Response, error) {
						if req.Method != http.MethodGet || req.Header.Get("If-None-Match") != "" || req.Header.Get("If-Modified-Since") != "" ||
							req.Header.Get("Cache-Control") != "no-cache, no-store" {
							return nil, errors.New("fixture requires an unconditional fresh GET")
						}
						resp := &http.Response{Request: req, Header: make(http.Header), Body: http.NoBody}
						switch {
						case req.URL.Host == "raw.githubusercontent.com" && strings.HasSuffix(req.URL.EscapedPath(), "/marketplace/v3/catalog.json"):
							if reads >= 2 {
								return nil, errors.New("fixture received an extra catalogue read")
							}
							reads++
							endpoint := firstEndpoint
							if reads == 2 && tc.secondURL != "" {
								endpoint = tc.secondURL
							}
							resp.StatusCode = http.StatusFound
							resp.Header.Set("Location", endpoint)
						case req.URL.String() == firstEndpoint || (tc.secondURL != "" && req.URL.String() == tc.secondURL):
							body := approvedBody
							if reads == 2 && tc.secondBody != "" {
								body = tc.secondBody
							}
							resp.StatusCode = http.StatusOK
							resp.Body = io.NopCloser(strings.NewReader(body))
						default:
							return nil, fmt.Errorf("unexpected fixture request to %s", req.URL)
						}
						return resp, nil
					}),
				},
				prepareRun: func(work context.Context, run *globalProjectProviderRun) error {
					atBoundary <- run
					if tc.wantPrepare {
						<-work.Done() // CloseOwnedOperations must cancel this exact operation.
					}
					return stop
				},
			}
			selection, err := api.selectTrailPackageForPreparation(ctx)
			if err != nil || selection.effective != firstEndpoint || reads != 1 {
				t.Fatalf("first selection: reads=%d err=%v", reads, err)
			}
			receiver := api
			if tc.foreignAPI {
				receiver = NewAPI()
				receiver.projectProviderPackageComposition = api.projectProviderPackageComposition
			}
			callCtx := ctx
			if tc.foreignScope {
				other, cancelOther := context.WithCancel(ctx)
				defer cancelOther()
				callCtx = other
			}
			if !tc.wantPrepare {
				_, _, err := receiver.executeSelectedTrailPackage(callCtx, selection, tc.intent)
				if !errors.Is(err, errProjectProviderSelectionChanged) || reads != tc.wantReads {
					t.Fatalf("refusal: reads=%d err=%v", reads, err)
				}
				if len(atBoundary) != 0 || receiver.stdioBridgeAdmissions.changed != nil || len(receiver.stdioBridgeAdmissions.entries) != 0 {
					t.Fatal("a refused selection entered original custody")
				}
				return
			}

			type outcome struct {
				result ProjectProviderPackageResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := receiver.prepareSelectedTrailPackage(callCtx, selection)
				done <- outcome{result, err}
			}()
			select {
			case run := <-atBoundary:
				if !reflect.DeepEqual(run.args, []string{"root", "--global", "--loglevel=silent"}) ||
					run.executeAttempted || run.recorder != nil || run.root != 0 || run.result.Original != nil {
					t.Error("the callback did not receive the original pre-acquisition invocation")
				}
				custody.mu.Lock()
				count := len(custody.entries)
				reservation := custody.entries["project-provider:"+projectProviderPackageKey(selection.identity.pkg.Name)]
				active := reservation != nil && reservation.active && reservation.packagePreparation.api == api
				custody.mu.Unlock()
				if count != 1 || !active || reads != tc.wantReads {
					t.Errorf("original reservation: reads=%d reservations=%d active=%v", reads, count, active)
				}
			case result := <-done:
				t.Fatalf("returned before original preparation: %v", result.err)
			case <-ctx.Done():
				t.Fatal("original package owner did not reach fake preparation")
			}
			if err := api.CloseOwnedOperations(ctx); err != nil {
				t.Fatalf("same API did not settle original custody: %v", err)
			}
			select {
			case outcome := <-done:
				if !errors.Is(outcome.err, stop) || !outcome.result.SettlementComplete || outcome.result.CleanupPending ||
					outcome.result.ReadbackVerified || outcome.result.Published {
					t.Fatalf("original settlement: result=%+v err=%v", outcome.result, outcome.err)
				}
			case <-ctx.Done():
				t.Fatal("original package operation did not return")
			}
			custody.mu.Lock()
			closed, remaining := custody.closed, len(custody.entries)
			custody.mu.Unlock()
			if !closed || remaining != 0 {
				t.Fatalf("closed=%v remaining=%d", closed, remaining)
			}
		})
	}
}

func TestProjectProviderNPMJSONRequiresCompleteObject(t *testing.T) {
	for _, junk := range []string{" {}", " x"} {
		if _, _, err := parseGlobalProjectProviderList([]byte("{}"+junk), 1, "@trailhq/trail-code"); err == nil {
			t.Errorf("npm listing accepted trailing bytes %q", junk)
		}
		if _, err := parseGlobalProjectProviderMetadata([]byte(`{"name":"@trailhq/trail-code","version":"1","bin":{"trail":"cli.js"}}`+junk), "@trailhq/trail-code", "trail"); err == nil {
			t.Errorf("npm manifest accepted trailing bytes %q", junk)
		}
	}
}
