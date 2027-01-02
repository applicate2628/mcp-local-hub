package api

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

const officialTrailMetadataURL = "https://registry.npmjs.org/@trailhq%2ftrail-code/latest"

func TestResolveOfficialProjectProviderReleaseFresh(t *testing.T) {
	entry := officialTrailReleaseTestEntry(t)
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(officialTrailMetadataURL)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(u, []*http.Cookie{{Name: "registry-session", Value: "private-test-cookie"}})
	digest := sha512.Sum512([]byte("fixture"))
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
	versions := []string{"1.2.3", "1.3.0-rc.1+build.42"}
	var requests int
	client := &http.Client{
		Jar: jar,
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if requests >= len(versions) {
				t.Fatal("unexpected additional request")
			}
			version := versions[requests]
			requests++
			if req.Method != http.MethodGet || req.URL.String() != officialTrailMetadataURL {
				t.Fatalf("unexpected npm metadata request: %s %s", req.Method, req.URL)
			}
			for _, header := range []string{"Authorization", "Cookie", "Proxy-Authorization", "If-None-Match"} {
				if req.Header.Get(header) != "" {
					t.Fatalf("unexpected request header %s", header)
				}
			}
			if req.Header.Get("Cache-Control") != "no-cache, no-store" {
				t.Fatal("metadata request did not require a fresh response")
			}
			if _, bounded := req.Context().Deadline(); !bounded {
				t.Fatal("metadata request has no deadline")
			}
			return projectProviderReleaseTestResponse(req, 200, officialTrailReleaseTestMetadata(version, integrity)), nil
		}),
	}
	for _, version := range versions {
		release, err := resolveOfficialProjectProviderRelease(context.Background(), client, entry)
		if err != nil {
			t.Fatal(err)
		}
		want := projectProviderRelease{
			name: "@trailhq/trail-code", version: version, bin: "trail", binPath: "dist/bin/trail.js",
			tarball:   "https://registry.npmjs.org/@trailhq/trail-code/-/trail-code-" + version + ".tgz",
			integrity: integrity, digest: digest,
		}
		if release == nil || *release != want {
			t.Fatalf("release = %#v, want %#v", release, want)
		}
	}
	if requests != len(versions) {
		t.Fatalf("requests = %d, want %d", requests, len(versions))
	}
}

func TestResolveOfficialProjectProviderReleaseRejectsUnqualifiedMetadata(t *testing.T) {
	entry := officialTrailReleaseTestEntry(t)
	digest := sha512.Sum512([]byte("fixture"))
	integrity := "sha512-" + base64.StdEncoding.EncodeToString(digest[:])
	body := officialTrailReleaseTestMetadata("1.2.3", integrity)
	for _, tc := range []struct {
		name, old, replacement string
	}{
		{"wrong package", "\"name\":\"@trailhq/trail-code\"", "\"name\":\"trail-code\""},
		{"duplicate name", "\"name\":", "\"name\":\"@trailhq/trail-code\",\"name\":"},
		{"short version", "\"version\":\"1.2.3\"", "\"version\":\"1.2\""},
		{"version range", "\"version\":\"1.2.3\"", "\"version\":\"^1.2.3\""},
		{"ambiguous numeric version", "\"version\":\"1.2.3\"", "\"version\":\"01.2.3\""},
		{"ambiguous numeric prerelease", "\"version\":\"1.2.3\"", "\"version\":\"1.2.3-01\""},
		{"wrong bin", "\"trail\":\"dist/bin/trail.js\"", "\"other\":\"dist/bin/trail.js\""},
		{"duplicate bin", "\"trail\":", "\"trail\":\"dist/bin/trail.js\",\"trail\":"},
		{"case-aliased bin", "\"trail\":", "\"TRAIL\":\"other.js\",\"trail\":"},
		{"traversal in bin", "\"dist/bin/trail.js\"", "\"dist/../trail.js\""},
		{"alternate stream in bin", "\"dist/bin/trail.js\"", "\"dist/bin/trail.js:stream\""},
		{"reserved device in bin", "\"dist/bin/trail.js\"", "\"dist/NUL.js\""},
		{"tarball host", "registry.npmjs.org", "registry.example.org"},
		{"tarball credentials", "registry.npmjs.org", "user:fixture-secret@registry.npmjs.org"},
		{"tarball wrong version", "-1.2.3.tgz", "-1.2.4.tgz"},
		{"tarball query", ".tgz\"", ".tgz?x=1\""},
		{"duplicate dist member", "\"tarball\":", "\"tarball\":null,\"tarball\":"},
		{"null integrity", fmt.Sprintf("%q", integrity), "null"},
		{"weaker integrity", integrity, "sha1-" + base64.StdEncoding.EncodeToString(digest[:20])},
		{"short SHA512 digest", integrity, "sha512-" + base64.StdEncoding.EncodeToString(digest[:63])},
		{"two integrity records", integrity, integrity + " " + integrity},
		{"integrity line break", integrity, integrity + "\n"},
		{"trailing JSON", "\"fixture-field\":true}", "\"fixture-field\":true}{}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(body, tc.old) {
				t.Fatal("fixture does not contain mutation point")
			}
			payload := strings.Replace(body, tc.old, tc.replacement, 1)
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return projectProviderReleaseTestResponse(req, 200, payload), nil
			})}
			release, err := resolveOfficialProjectProviderRelease(context.Background(), client, entry)
			if err == nil || release != nil {
				t.Fatalf("got release %#v and error %v for unqualified metadata", release, err)
			}
			if strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("error disclosed registry metadata credentials")
			}
		})
	}
}

func TestResolveOfficialProjectProviderReleaseStopsBeforeUnqualifiedRequest(t *testing.T) {
	for _, modify := range []func(*MarketplaceEntry){
		func(entry *MarketplaceEntry) { entry.ID = "other" },
		func(entry *MarketplaceEntry) { entry.Kind = "ordinary" },
		func(entry *MarketplaceEntry) { entry.Service = "rea" },
		func(entry *MarketplaceEntry) { entry.Package = nil },
		func(entry *MarketplaceEntry) { entry.Package.Manager = "other" },
		func(entry *MarketplaceEntry) { entry.Package.Name = "https://example.org/payload" },
		func(entry *MarketplaceEntry) { entry.Package.Channel = "1.2.3" },
		func(entry *MarketplaceEntry) { entry.Package.Bin = "other" },
	} {
		entry := officialTrailReleaseTestEntry(t)
		modify(&entry)
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			t.Fatal("unqualified identity made a request")
			return nil, nil
		})}
		if release, err := resolveOfficialProjectProviderRelease(context.Background(), client, entry); err == nil || release != nil {
			t.Fatalf("accepted unqualified catalog entry, release %#v, err %v", release, err)
		}
	}
}

func TestResolveOfficialProjectProviderReleaseRedirectAndFailure(t *testing.T) {
	entry := officialTrailReleaseTestEntry(t)
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusNotModified, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			requests := 0
			client := &http.Client{
				CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return nil },
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					requests++
					if requests != 1 {
						t.Fatal("HTTP failure caused a redirect or retry")
					}
					resp := projectProviderReleaseTestResponse(req, status, "")
					resp.Header.Set("Location", "https://elsewhere.example.org/metadata")
					return resp, nil
				}),
			}
			if release, err := resolveOfficialProjectProviderRelease(context.Background(), client, entry); err == nil || release != nil {
				t.Fatalf("unexpected HTTP failure outcome, release %#v, err %v", release, err)
			}
			if requests != 1 {
				t.Fatalf("requests = %d, want exactly one", requests)
			}
		})
	}
}

func TestResolveOfficialProjectProviderReleaseMalformedRedirect(t *testing.T) {
	entry := officialTrailReleaseTestEntry(t)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := projectProviderReleaseTestResponse(req, http.StatusTemporaryRedirect, "")
		resp.Header.Set("Location", "https://user:fixture-secret@elsewhere.example.org/%zz")
		return resp, nil
	})}
	if release, err := resolveOfficialProjectProviderRelease(context.Background(), client, entry); err == nil || release != nil {
		t.Fatal("accepted a malformed redirect")
	} else if strings.Contains(err.Error(), "fixture-secret") {
		t.Fatal("error disclosed credentials from the malformed redirect URL")
	}
}
func officialTrailReleaseTestEntry(t *testing.T) MarketplaceEntry {
	t.Helper()
	catalog, err := ParseMarketplaceCatalog([]byte("{\"schema_version\":\"3\",\"entries\":[" + trailProviderTestRow + "]}"))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := selectProjectProviderPackage(catalog, "trail")
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func officialTrailReleaseTestMetadata(version, integrity string) string {
	return fmt.Sprintf("{\"name\":\"@trailhq/trail-code\",\"version\":%q,\"bin\":{\"trail\":\"dist/bin/trail.js\"},\"dist\":{\"tarball\":\"https://registry.npmjs.org/@trailhq/trail-code/-/trail-code-%s.tgz\",\"integrity\":%q},\"fixture-field\":true}", version, version, integrity)
}

func projectProviderReleaseTestResponse(req *http.Request, status int, payload string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(payload)),
		Request:    req,
	}
}
