package registration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	// ActionProfileAmended records the approved party profile revision and
	// links it to the immutable stored change set.
	ActionProfileAmended = "profile_amended"

	profileFieldRoot      = "/profile"
	bankReferencePath     = "/profile/bank_reference"
	changeSetReferenceTag = "changeset-"
	redactedFieldChange   = "[REDACTED]"
	reasonInvalidValue    = "invalid"
)

// ChangeAttachment identifies a specific upload for the existing officer link API.
type ChangeAttachment struct {
	Reference string `json:"reference"`
	Revision  int    `json:"revision"`
	Version   int    `json:"version"`
}

// FieldChange is one protected before/after field difference for a proposal.
type FieldChange struct {
	FieldPath          string             `json:"field_path"`
	Before             protected.Value    `json:"before"`
	After              protected.Value    `json:"after"`
	EvidenceReferences []string           `json:"evidence_references"`
	Attachments        []ChangeAttachment `json:"attachments,omitempty"`
}

// ChangeSetReview is the scoped, revision-paired view of a proposal's changes.
type ChangeSetReview struct {
	Request      string        `json:"request"`
	ChangeSet    string        `json:"change_set"`
	FromRevision int           `json:"from_revision"`
	ToRevision   int           `json:"to_revision"`
	Changes      []FieldChange `json:"changes"`
}

func (c FieldChange) safeText() string {
	return "FieldChange{field_path:" + c.FieldPath + ", before:" + redactedFieldChange +
		", after:" + redactedFieldChange + ", evidence_references:" + redactedFieldChange + "}"
}

// String returns a redacted representation.
func (c FieldChange) String() string {
	return c.safeText()
}

// Format redacts protected values for every fmt verb.
func (c FieldChange) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, c.safeText())
}

// GoString returns a redacted Go-syntax representation for %#v.
func (c FieldChange) GoString() string {
	return c.safeText()
}

// LogValue redacts protected values for slog.
func (c FieldChange) LogValue() slog.Value {
	return slog.StringValue(c.safeText())
}

func (r ChangeSetReview) safeText() string {
	return "ChangeSetReview{request:" + r.Request + ", change_set:" + r.ChangeSet +
		", from_revision:" + strconv.Itoa(r.FromRevision) +
		", to_revision:" + strconv.Itoa(r.ToRevision) +
		", changes:" + redactedFieldChange + "}"
}

// String returns a redacted representation.
func (r ChangeSetReview) String() string {
	return r.safeText()
}

// Format redacts protected values for every fmt verb.
func (r ChangeSetReview) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, r.safeText())
}

// GoString returns a redacted Go-syntax representation for %#v.
func (r ChangeSetReview) GoString() string {
	return r.safeText()
}

// LogValue redacts protected values for slog.
func (r ChangeSetReview) LogValue() slog.Value {
	return slog.StringValue(r.safeText())
}

type storedFieldChange struct {
	FieldPath          string
	BeforeCiphertext   []byte
	AfterCiphertext    []byte
	EvidenceReferences []string
	Attachments        []ChangeAttachment
}

type fieldDifference struct {
	FieldPath string
	Before    json.RawMessage
	After     json.RawMessage
}

func diffProfileValues(base, proposed party.Profile) ([]fieldDifference, error) {
	oldFields, err := flattenProfile(base)
	if err != nil {
		return nil, err
	}
	newFields, err := flattenProfile(proposed)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(oldFields)+len(newFields))
	seen := make(map[string]struct{}, len(oldFields)+len(newFields))
	for path := range oldFields {
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	for path := range newFields {
		if _, exists := seen[path]; exists {
			continue
		}
		seen[path] = struct{}{}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	changes := make([]fieldDifference, 0)
	for _, path := range paths {
		before := oldFields[path]
		if len(before) == 0 {
			before = json.RawMessage("null")
		}
		after := newFields[path]
		if len(after) == 0 {
			after = json.RawMessage("null")
		}
		if string(before) == string(after) {
			continue
		}
		changes = append(changes, fieldDifference{FieldPath: path, Before: before, After: after})
	}
	return changes, nil
}

func flattenProfile(profile party.Profile) (map[string]json.RawMessage, error) {
	data, err := profile.StoredJSON()
	if err != nil {
		return nil, fmt.Errorf("encode profile for change capture: %w", err)
	}
	var root any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("decode profile for change capture: %w", err)
	}
	out := make(map[string]json.RawMessage)
	if err := flattenJSONValue(profileFieldRoot, root, out); err != nil {
		return nil, err
	}
	return out, nil
}

func flattenJSONValue(pointer string, value any, out map[string]json.RawMessage) error {
	switch typed := value.(type) {
	case map[string]any:
		return flattenJSONObject(pointer, typed, out)
	case []any:
		return flattenJSONArray(pointer, typed, out)
	default:
		return storeFlattenedLeaf(pointer, value, out)
	}
}

func flattenJSONObject(pointer string, typed map[string]any, out map[string]json.RawMessage) error {
	if len(typed) == 0 {
		return storeFlattenedLeaf(pointer, typed, out)
	}
	keys := make([]string, 0, len(typed))
	for key := range typed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := flattenJSONValue(pointer+"/"+escapePointerToken(key), typed[key], out); err != nil {
			return err
		}
	}
	return nil
}

func flattenJSONArray(pointer string, typed []any, out map[string]json.RawMessage) error {
	if len(typed) == 0 {
		return storeFlattenedLeaf(pointer, typed, out)
	}
	for index, item := range typed {
		if err := flattenJSONValue(pointer+"/"+strconv.Itoa(index), item, out); err != nil {
			return err
		}
	}
	return nil
}

func storeFlattenedLeaf(pointer string, value any, out map[string]json.RawMessage) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode profile field %s: %w", pointer, err)
	}
	out[pointer] = raw
	return nil
}

func escapePointerToken(token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	return strings.ReplaceAll(token, "/", "~1")
}

type changeEvidence struct {
	general []string
	bank    []string
}

func (s *Service) loadChangeEvidence(ctx context.Context, db store.DBTX, app Application) (changeEvidence, error) {
	general := map[string]struct{}{}
	bank := map[string]struct{}{}
	if app.Profile.Evidence != nil && app.Profile.Evidence.Reference != nil {
		addEvidenceReference(general, *app.Profile.Evidence.Reference)
	}
	rows, err := db.Query(ctx,
		`SELECT provider, evidence_token, basis_reference
		 FROM verification_check
		 WHERE application = $1 AND revision = $2
		 ORDER BY provider, cycle, attempt, id`,
		app.Reference, app.Revision,
	)
	if err != nil {
		return changeEvidence{}, fmt.Errorf("load change evidence: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var provider, token, basis string
		if err := rows.Scan(&provider, &token, &basis); err != nil {
			return changeEvidence{}, fmt.Errorf("scan change evidence: %w", err)
		}
		target := general
		if provider == "bank" {
			target = bank
		}
		addEvidenceReference(target, token)
		addEvidenceReference(target, basis)
	}
	if err := rows.Err(); err != nil {
		return changeEvidence{}, fmt.Errorf("iterate change evidence: %w", err)
	}
	return changeEvidence{general: sortedEvidence(general), bank: sortedEvidence(bank)}, nil
}

func addEvidenceReference(set map[string]struct{}, value string) {
	value = strings.TrimSpace(value)
	if value != "" {
		set[value] = struct{}{}
	}
}

func sortedEvidence(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func evidenceForField(evidence changeEvidence, fieldPath string) []string {
	set := map[string]struct{}{}
	for _, value := range evidence.general {
		addEvidenceReference(set, value)
	}
	if fieldPath == bankReferencePath {
		for _, value := range evidence.bank {
			addEvidenceReference(set, value)
		}
	}
	return sortedEvidence(set)
}
