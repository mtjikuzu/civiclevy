package outbox

import "github.com/mtjikuzu/civiclevy/internal/domain"

const transitionSchema = "TransitionData"

// ValidatePayload checks the complete message before projection or deduplication.
// Legacy routed tasks already had a version but no component name.
func (e Event) ValidatePayload() error {
	d := e.Data
	if e.Type == TaskEventType || e.Type == RefundClearanceEventType {
		_, err := ReadTaskEvent(e)
		return err
	}
	schema := domain.PayloadSchema{SchemaID: d.SchemaID, SchemaVersion: d.SchemaVersion}
	if err := schema.CheckSchema(transitionSchema); err != nil {
		return err
	}
	if d.SchemaVersion == 0 {
		return nil
	}
	return e.validateTransition()
}

func (e Event) validateTransition() error {
	d := e.Data
	if e.ID == "" || e.Subject == "" || e.Sequence < 1 || e.Time.IsZero() || e.SpecVersion != SpecVersion || e.Source != Source {
		return domain.ErrMalformedPayload
	}
	if d.Action == "" || d.Target == "" || d.Revision < 1 || d.ChangedFields == nil || e.Type != EventType(d.Action) {
		return domain.ErrMalformedPayload
	}
	return nil
}
