package auth

import (
	"context"
	"net"
	"net/http"
	"strings"
)

// DeviceFingerprintHeader carries an opaque device fingerprint supplied with a
// request. The value is recorded as request metadata, never interpreted as
// authorization input.
const DeviceFingerprintHeader = "X-Device-Fingerprint"

// RequestMetadata is the trusted transport context attached to a request:
// either the client IP address or a device fingerprint, whichever the request
// carries.
type RequestMetadata struct {
	IPAddress         string
	DeviceFingerprint string
}

type requestMetadataContextKey struct{}

// WithRequestMetadata attaches m to ctx.
func WithRequestMetadata(ctx context.Context, m RequestMetadata) context.Context {
	return context.WithValue(ctx, requestMetadataContextKey{}, m)
}

// RequestMetadataFrom returns the request metadata attached to ctx.
func RequestMetadataFrom(ctx context.Context) RequestMetadata {
	m, _ := ctx.Value(requestMetadataContextKey{}).(RequestMetadata)
	return m
}

// RequestMetadataFromHTTP extracts the client IP address and device
// fingerprint carried by r. RemoteAddr supplies the IP; the device fingerprint
// comes from DeviceFingerprintHeader when present.
func RequestMetadataFromHTTP(r *http.Request) RequestMetadata {
	return RequestMetadata{
		IPAddress:         clientIPAddress(r.RemoteAddr),
		DeviceFingerprint: strings.TrimSpace(r.Header.Get(DeviceFingerprintHeader)),
	}
}

func clientIPAddress(remoteAddr string) string {
	remoteAddr = strings.TrimSpace(remoteAddr)
	if remoteAddr == "" {
		return ""
	}
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
