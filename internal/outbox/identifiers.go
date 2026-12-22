package outbox

import "fmt"

const targetKindTaxpayer = "taxpayer"

// identifier rejects contradictory aliases before any deduplication.
func identifier(field string, values ...string) (string, error) {
	var value string
	for _, v := range values {
		if v == "" {
			continue
		}
		if value != "" && value != v {
			return "", fmt.Errorf("conflicting identifiers for %s", field)
		}
		value = v
	}
	return value, nil
}

func (d TransitionData) canonicalTask() (TaskPayload, error) {
	var p TaskPayload
	switch {
	case d.TaskPayload != nil:
		p = *d.TaskPayload
	case d.CaseRef != "" && d.TaskDeadline != nil:
		p.Deadline = *d.TaskDeadline
	default:
		return p, fmt.Errorf("invalid task event payload: missing task payload")
	}
	var err error
	p.CaseReference, err = identifier("case_reference", d.CaseReference, d.CaseRef, p.CaseReference)
	if err != nil {
		return TaskPayload{}, err
	}
	// A flat legacy notice has task_action. A complete v1 nested notice
	// must still supply its own action even if the envelope mirrors it.
	if d.CaseRef == "" && p.Action == "" {
		return TaskPayload{}, fmt.Errorf("invalid task event payload: missing action")
	}
	p.Action, err = identifier("task_payload.action", p.Action, d.TaskAction)
	if err != nil {
		return TaskPayload{}, err
	}
	p.Registration, err = identifier("registration_reference", d.RegistrationReference, d.Registration, p.Registration)
	if err != nil {
		return TaskPayload{}, err
	}
	return validateTaskDestinationAndPayload(d.Destination, p)
}

// CanonicalData resolves aliases on a copy. Only legacy Filing messages
// without a target kind use target alone to identify the taxpayer. Typed
// events still require the explicit identifier and must agree with its mirror.
func (e Event) CanonicalData() (TransitionData, error) {
	if err := e.ValidatePayload(); err != nil {
		return TransitionData{}, err
	}
	d := e.Data
	var err error
	d.RegistrationReference, err = identifier("registration_reference", d.RegistrationReference, d.Registration)
	if err != nil {
		return TransitionData{}, err
	}
	d.CaseReference, err = identifier("case_reference", d.CaseReference, d.CaseRef)
	if err != nil {
		return TransitionData{}, err
	}
	switch e.Type {
	case EventType(ActionYearEndChange), EventType(ActionAmendmentDecision):
		d.RequestReference, err = identifier("request_reference", d.RequestReference, d.Amendment)
		if err != nil {
			return TransitionData{}, err
		}
	}
	var target string
	switch e.Type {
	case EventType(ActionYearEndChange), EventType(ActionFilingRegistrationStart):
		if d.TargetKind == "" || (d.TargetKind == targetKindTaxpayer && (d.TaxpayerReference != "" || d.Taxpayer != "")) {
			target = d.Target
		}
	}
	d.TaxpayerReference, err = identifier("taxpayer_reference", d.TaxpayerReference, d.Taxpayer, target)
	if err != nil {
		return TransitionData{}, err
	}
	return d, nil
}
