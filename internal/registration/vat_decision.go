package registration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	vatSubmission = "submission"
	vatApproval   = "approval"
)

type vatInput struct {
	reference string
	revision  int
}

func (s *Service) recordVAT(ctx context.Context, tx pgx.Tx, target, phase string, input vatInput, records countrypack.VATRecords) error {
	if len(records) == 0 {
		return nil
	}
	data, err := json.Marshal(s.pack)
	if err != nil {
		return err
	}
	checksum := s.pack.Checksum()
	if _, err = tx.Exec(ctx, `INSERT INTO pack_archive(checksum,edition) VALUES ($1,$2) ON CONFLICT DO NOTHING`, checksum, data); err != nil {
		return err
	}
	for _, r := range records {
		if _, err = tx.Exec(ctx, `INSERT INTO vat_decision(target,phase,input_reference,input_revision,checksum,basis)
 VALUES ($1,$2,$3,$4,$5,$6)`, target, phase, input.reference, input.revision, checksum, r); err != nil {
			return err
		}
	}
	return nil
}

// ReplayVATDecision reads a single historical decision without consulting current policy.
func ReplayVATDecision(ctx context.Context, db store.DBTX, id int64) (countrypack.TaxDecision, error) {
	var record countrypack.VATRecord
	var checksum string
	var data []byte
	err := db.QueryRow(ctx, `SELECT d.basis,d.checksum,a.edition FROM vat_decision d
 JOIN pack_archive a USING (checksum) WHERE d.id=$1`, id).Scan(&record, &checksum, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return countrypack.TaxDecision{}, countrypack.ErrReplayUnavailable
	}
	if err != nil {
		return countrypack.TaxDecision{}, err
	}
	return record.Replay(data, checksum)
}

func vatRecheckPhase(state string) string {
	switch state {
	case TypeRegistrationStatePending:
		return vatApproval
	case TypeRegistrationStateApproved:
		return "activation"
	case TypeRegistrationStateSuspended:
		return "reactivation"
	default:
		return "review"
	}
}

func (s *Service) recordLaterVAT(ctx context.Context, tx pgx.Tx, profile partyRecord, regs []TypeRegistration, records countrypack.VATRecords) error {
	for i, r := range records {
		index := slices.IndexFunc(regs, func(reg TypeRegistration) bool {
			return reg.Type == r.Type && reg.BranchReference == r.BranchReference
		})
		if index < 0 {
			return errors.New("missing registration for VAT decision")
		}
		input := vatInput{profile.Reference, profile.Revision}
		if err := s.recordVAT(ctx, tx, regs[index].Reference, vatSubmission, input, records[i:i+1]); err != nil {
			return err
		}
	}
	return nil
}
