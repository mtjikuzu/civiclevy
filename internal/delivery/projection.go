package delivery

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

// filterDeliveryEvent projects the transport-neutral event payload to the
// fields grant permits, retaining envelope identity and routing metadata.
func filterDeliveryEvent(grant auth.Principal, event Event) (Event, error) {
	if grantPermitsAll(grant) {
		return event, nil
	}
	var payload map[string]any
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return Event{}, err
	}
	filtered, ok := filterJSON(grant, "", payload).(map[string]any)
	out := event
	out.Data = json.RawMessage(`{}`)
	if !ok || len(filtered) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		return Event{}, err
	}
	out.Data = encoded
	return out, nil
}

func filterEvent(grant auth.Principal, event outbox.Event) (outbox.Event, error) {
	if grantPermitsAll(grant) {
		return event, nil
	}
	raw, err := json.Marshal(event.Data)
	if err != nil {
		return outbox.Event{}, err
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return outbox.Event{}, err
	}
	filtered, ok := filterJSON(grant, "", payload).(map[string]any)
	out := event
	out.Data = outbox.TransitionData{}
	if !ok || len(filtered) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(filtered)
	if err != nil {
		return outbox.Event{}, err
	}
	if err := json.Unmarshal(encoded, &out.Data); err != nil {
		return outbox.Event{}, err
	}
	return out, nil
}

func grantPermitsAll(grant auth.Principal) bool {
	for _, scope := range grant.Fields {
		if strings.TrimSpace(scope) == "*" {
			return true
		}
	}
	return false
}

func filterJSON(grant auth.Principal, prefix string, value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return filterObjectJSON(grant, prefix, typed)
	case []any:
		return filterArrayJSON(grant, prefix, typed)
	default:
		if pathPermitted(grant, prefix) {
			return value
		}
		return nil
	}
}

func filterObjectJSON(grant auth.Principal, prefix string, typed map[string]any) any {
	out := make(map[string]any, len(typed))
	for key, child := range typed {
		path := prefix + "/" + escapePointer(key)
		if pathPermitted(grant, path) {
			out[key] = child
			continue
		}
		if projected := filterJSON(grant, path, child); projected != nil {
			out[key] = projected
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func filterArrayJSON(grant auth.Principal, prefix string, typed []any) any {
	out := make([]any, 0, len(typed))
	for i, child := range typed {
		path := prefix + "/" + strconv.Itoa(i)
		if pathPermitted(grant, path) {
			out = append(out, child)
			continue
		}
		if projected := filterJSON(grant, path, child); projected != nil {
			out = append(out, projected)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func pathPermitted(grant auth.Principal, path string) bool {
	return grant.FieldScoped(path) || grant.FieldScoped("/data"+path)
}

func escapePointer(segment string) string {
	segment = strings.ReplaceAll(segment, "~", "~0")
	return strings.ReplaceAll(segment, "/", "~1")
}
