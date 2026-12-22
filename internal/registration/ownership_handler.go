package registration

import (
	"fmt"
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
)

func buildBODSExport(taxpayer TaxpayerSummary, version OwnershipVersion, parties []OwnershipParty) BODSExport {
	export := BODSExport{
		Version: "0.4", Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN,
		OwnershipVer: version.Version,
		Entity: BODSEntity{
			StatementID: fmt.Sprintf("entity-%s", taxpayer.Reference), StatementType: "entity",
			RecordID: taxpayer.Reference, Name: taxpayer.TIN,
		},
		Persons:       make([]BODSPerson, 0, len(parties)),
		Relationships: make([]BODSRelationship, 0, len(parties)),
	}
	for i, party := range parties {
		id := fmt.Sprintf("person-%s-%d", taxpayer.Reference, i+1)
		export.Persons = append(export.Persons, BODSPerson{
			StatementID: id, StatementType: "person", RecordID: id, FullName: party.FullName, PEP: party.PEP,
		})
		export.Relationships = append(export.Relationships, BODSRelationship{
			StatementID:   fmt.Sprintf("relationship-%s-%d", taxpayer.Reference, i+1),
			StatementType: "relationship", RecordID: fmt.Sprintf("rel-%d", i+1),
			Subject: taxpayer.Reference, InterestedParty: id, Role: party.Role,
			ProfitPercent: party.ProfitPercent, OwnershipPercent: party.OwnershipPercent, VotingPercent: party.VotingPercent,
			EffectiveControl: party.EffectiveControl,
			Qualified:        partyQualifies(party, version.ThresholdPercent),
		})
	}
	return export
}

func (h handler) handleOwnershipSubmit(w http.ResponseWriter, r *http.Request) {
	principal, req, ok := decodeAction[OwnershipRequest](w, r)
	if !ok {
		return
	}
	decl, err := h.svc.SubmitOwnershipDeclaration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), req)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, decl)
}

func (h handler) handleOwnershipApprove(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeMethodNotAllowed(w, r, http.MethodPost)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	version, err := h.svc.ApproveOwnershipDeclaration(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"), r.PathValue("reference"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, version)
}

func (h handler) handleOwnershipExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeMethodNotAllowed(w, r, http.MethodGet)
		return
	}
	principal, ok := principalFrom(w, r)
	if !ok {
		return
	}
	export, err := h.svc.ExportOwnership(r.Context(), principal, api.RequestID(r.Context()),
		r.PathValue("tin"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, export)
}
