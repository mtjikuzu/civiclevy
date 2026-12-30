package payments

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// ProviderCallbacksPath receives signed callbacks for configured payment
// providers.
const ProviderCallbacksPath = "/api/v1/payment-providers/{provider}/callbacks"

// Callback signing headers and the recorded event state.
const (
	CallbackTimestampHeader = "X-Callback-Timestamp"
	CallbackSignatureHeader = "X-Callback-Signature"
	ProviderEventRecorded   = "recorded"
	providerEventTargetKind = "provider_event"
	providerEventAction     = "provider_event_recorded"
)

const (
	callbackReferenceKey     = "provider_reference"
	callbackReferencePointer = "/" + callbackReferenceKey
	callbackAmountPointer    = "/amount"
	callbackReasonMissing    = "missing"
	callbackReasonInvalid    = "invalid"
	callbackInvalidAmount    = "invalid_amount"
	callbackSignaturePointer = "/signature"
	callbackTimestampPointer = "/timestamp"
)

// ProviderCallbackRequest names the callback fields used to record a payment.
// Providers may include further fields; the whole body is stored.
type ProviderCallbackRequest struct {
	ProviderReference string `json:"provider_reference"`
	EndToEndID        string `json:"end_to_end_id,omitempty"`
	EntryReference    string `json:"entry_reference,omitempty"`
	Amount            string `json:"amount"`
	Channel           string `json:"channel,omitempty"`
	PaymentReference  string `json:"payment_reference,omitempty"`
	PayerReference    string `json:"payer_reference,omitempty"`
}

// ProviderCallbackReceipt is the answer to one accepted provider callback.
type ProviderCallbackReceipt struct {
	Provider          string    `json:"provider"`
	ProviderReference string    `json:"provider_reference"`
	State             string    `json:"state"`
	ReceivedAt        time.Time `json:"received_at"`
}

type providerEvent struct {
	parsedProviderCallback
	Provider      string
	ContentSHA256 string
	Signature     string
	SignedAt      time.Time
	ReceivedAt    time.Time
}

type parsedProviderCallback struct {
	EndToEndID        string
	EntryReference    string
	ProviderReference string
	AmountMinor       int64
	CanonicalBody     []byte
	Channel           string
	PaymentReference  string
	PayerReference    string
}

type callbackValidationError struct {
	Issues []api.FieldError
}

func (e *callbackValidationError) Error() string {
	return "callback validation failed"
}

// callbackSignature returns the lowercase hex HMAC-SHA256 of timestamp, a dot
// and the raw callback body using the provider secret.
func callbackSignature(secret []byte, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyCallbackSignature(secret []byte, timestamp, signature string, body []byte) bool {
	if len(secret) == 0 || timestamp == "" || signature == "" {
		return false
	}
	provided, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	expected, err := hex.DecodeString(callbackSignature(secret, timestamp, body))
	if err != nil {
		return false
	}
	return hmac.Equal(provided, expected)
}

func parseCallbackTimestamp(raw string) (time.Time, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return time.Time{}, errors.New("callback timestamp is missing or padded")
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, errors.New("callback timestamp is not Unix seconds")
	}
	return time.Unix(seconds, 0).UTC(), nil
}

func callbackTimestampFresh(signedAt, now time.Time, window time.Duration) bool {
	return !signedAt.Before(now.Add(-window)) && !signedAt.After(now.Add(window))
}

func callbackContentSHA256(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])
}

func decodeProviderCallbackJSON(body []byte) (map[string]any, []byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var raw any
	if err := decoder.Decode(&raw); err != nil {
		return nil, nil, api.ErrBadJSON
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, nil, api.ErrMultipleJSONValues
	}
	object, ok := raw.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("%w: callback body must be a JSON object", api.ErrBadJSON)
	}
	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: encode canonical callback body", api.ErrBadJSON)
	}
	return object, canonical, nil
}

func parseProviderCallback(body []byte, pack *countrypack.Pack) (parsedProviderCallback, error) {
	object, canonical, err := decodeProviderCallbackJSON(body)
	if err != nil {
		return parsedProviderCallback{}, err
	}
	issues, reference, amountMinor := validateCallbackFields(object, pack)
	rawChannel, supplied := object["channel"]
	channel, _ := rawChannel.(string)
	if supplied && strings.TrimSpace(channel) == "" {
		issues = append(issues, api.FieldError{
			Pointer: paymentChannelPointer, Reason: callbackReasonInvalid,
			Detail: "Supply a channel code.",
		})
	}
	if len(issues) > 0 {
		return parsedProviderCallback{}, &callbackValidationError{Issues: issues}
	}
	paymentRef, _ := object["payment_reference"].(string)
	payer, _ := object["payer_reference"].(string)
	id, _ := object[endToEndField].(string)
	entry, _ := object["entry_reference"].(string)
	return parsedProviderCallback{
		ProviderReference: reference, AmountMinor: amountMinor, CanonicalBody: canonical,
		Channel: strings.TrimSpace(channel), PaymentReference: strings.TrimSpace(paymentRef),
		PayerReference: strings.TrimSpace(payer),
		EndToEndID:     strings.TrimSpace(id), EntryReference: strings.TrimSpace(entry),
	}, nil
}

func validateCallbackFields(object map[string]any, pack *countrypack.Pack) ([]api.FieldError, string, int64) {
	var issues []api.FieldError
	reference, referenceIssue := callbackReferenceField(object)
	if referenceIssue != nil {
		issues = append(issues, *referenceIssue)
	}
	amountMinor, amountIssue := callbackAmountField(object, pack)
	if amountIssue != nil {
		issues = append(issues, *amountIssue)
	}
	return issues, reference, amountMinor
}

func callbackReferenceField(object map[string]any) (string, *api.FieldError) {
	raw, ok := object[callbackReferenceKey]
	if !ok {
		return "", &api.FieldError{
			Pointer: callbackReferencePointer, Reason: callbackReasonMissing,
			Detail: "provider_reference is required",
		}
	}
	value, ok := raw.(string)
	if !ok {
		return "", &api.FieldError{
			Pointer: callbackReferencePointer, Reason: callbackReasonInvalid,
			Detail: "provider_reference must be a string",
		}
	}
	reference := strings.TrimSpace(value)
	if reference == "" {
		return "", &api.FieldError{
			Pointer: callbackReferencePointer, Reason: callbackReasonMissing,
			Detail: "provider_reference is required",
		}
	}
	return reference, nil
}

func callbackAmountField(object map[string]any, pack *countrypack.Pack) (int64, *api.FieldError) {
	raw, ok := object["amount"]
	if !ok {
		return 0, &api.FieldError{
			Pointer: callbackAmountPointer, Reason: callbackReasonMissing,
			Detail: "amount is required",
		}
	}
	value, ok := raw.(string)
	if !ok {
		return 0, &api.FieldError{
			Pointer: callbackAmountPointer, Reason: callbackInvalidAmount,
			Detail: "amount must be a positive value at the pack scale",
		}
	}
	money, err := pack.Money(value)
	if err != nil || money.MinorUnits() <= 0 {
		return 0, &api.FieldError{
			Pointer: callbackAmountPointer, Reason: callbackInvalidAmount,
			Detail: "amount must be a positive value at the pack scale",
		}
	}
	return money.MinorUnits(), nil
}
