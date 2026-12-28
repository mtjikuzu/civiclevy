package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func TestRequestMetadataRoundTrip(t *testing.T) {
	t.Parallel()
	if got := RequestMetadataFrom(t.Context()); got != (RequestMetadata{}) {
		t.Fatalf("RequestMetadataFrom without value = %+v, want empty", got)
	}
	metadata := RequestMetadata{IPAddress: "203.0.113.10", DeviceFingerprint: "device-fp-1"}
	ctx := WithRequestMetadata(t.Context(), metadata)
	if got := RequestMetadataFrom(ctx); got != metadata {
		t.Fatalf("RequestMetadataFrom = %+v, want %+v", got, metadata)
	}
}

func TestRequestMetadataFromHTTP(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		remoteAddr string
		device     string
		want       RequestMetadata
	}{
		{
			name: "ip only with port", remoteAddr: "198.51.100.7:4321",
			want: RequestMetadata{IPAddress: "198.51.100.7"},
		},
		{
			name: "ip only ipv6", remoteAddr: "[::1]:8080",
			want: RequestMetadata{IPAddress: "::1"},
		},
		{
			name: "ip bare", remoteAddr: "203.0.113.9",
			want: RequestMetadata{IPAddress: "203.0.113.9"},
		},
		{
			name: "device fingerprint only", remoteAddr: "",
			device: " device-fp-42 ",
			want:   RequestMetadata{DeviceFingerprint: "device-fp-42"},
		},
		{
			name: "both carried", remoteAddr: "203.0.113.11:1234",
			device: "device-fp-11",
			want:   RequestMetadata{IPAddress: "203.0.113.11", DeviceFingerprint: "device-fp-11"},
		},
		{
			name: "empty request", remoteAddr: "",
			want: RequestMetadata{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
			req.RemoteAddr = tc.remoteAddr
			if tc.device != "" {
				req.Header.Set(DeviceFingerprintHeader, tc.device)
			}
			if got := RequestMetadataFromHTTP(req); got != tc.want {
				t.Fatalf("RequestMetadataFromHTTP = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestMiddlewareAttachesRequestMetadata(t *testing.T) {
	t.Parallel()
	p := testPrincipal()
	var got RequestMetadata
	var gotAttribution api.RequestMetadata
	handler := Middleware(NewStaticResolver(p))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = RequestMetadataFrom(r.Context())
		gotAttribution = api.RequestMetadataFrom(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", http.NoBody)
	req.RemoteAddr = "198.51.100.20:5555"
	req.Header.Set(DeviceFingerprintHeader, " device-fp-20 ")
	req.Header.Set(api.SessionReferenceHeader, " session-20 ")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	want := RequestMetadata{IPAddress: "198.51.100.20", DeviceFingerprint: "device-fp-20"}
	if got != want {
		t.Fatalf("attached request metadata = %+v, want %+v", got, want)
	}
	wantAttribution := api.RequestMetadata{SessionReference: "session-20", ClientAddress: "198.51.100.20"}
	if gotAttribution != wantAttribution {
		t.Fatalf("attached request attribution = %+v, want %+v", gotAttribution, wantAttribution)
	}
}
