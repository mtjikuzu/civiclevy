package filing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Return form fields that carry the declared turnover and the input and
// output VAT of a period.
const (
	returnTurnoverField  = "box_01_std_sales"
	returnInputVATField  = "box_03_input_vat"
	returnOutputVATField = "box_02_output_vat"
)

// ReturnVersionFacts is the declared turnover and VAT of one submitted return
// version in the pack currency's minor units. A nil metric was not present in
// the form content.
type ReturnVersionFacts struct {
	PeriodStart           string
	PeriodEnd             string
	DeclaredTurnoverMinor *int64
	InputVATMinor         *int64
	OutputVATMinor        *int64
}

// ReturnFactsQuery reads the financial facts of one submitted return version
// from Filing's runtime store.
type ReturnFactsQuery struct {
	Store *store.Store
}

// ReturnVersionFacts reads one return version belonging to taxpayer and tax
// type. An unknown return version is not found.
func (q *ReturnFactsQuery) ReturnVersionFacts(ctx context.Context,
	taxpayer, taxType, returnReference string, version int,
) (ReturnVersionFacts, error) {
	if q == nil || q.Store == nil {
		return ReturnVersionFacts{}, fmt.Errorf("filing return facts: filing store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return ReturnVersionFacts{}, err
	}
	if strings.TrimSpace(taxpayer) == "" || strings.TrimSpace(taxType) == "" ||
		strings.TrimSpace(returnReference) == "" || version < 1 {
		return ReturnVersionFacts{}, fmt.Errorf("filing return facts query requires taxpayer, tax type, return and a positive version")
	}
	var content []byte
	var out ReturnVersionFacts
	err := q.Store.QueryRow(ctx, `SELECT o.period_start, o.period_end, rv.content
		FROM return_version rv
		JOIN tax_return tr ON tr.reference = rv."return"
		JOIN obligation o ON o.reference = tr.obligation
		JOIN registration_view reg ON reg.registration_reference = o.registration_reference
		WHERE rv."return" = $1 AND rv.version_no = $2
		  AND reg.taxpayer_reference = $3 AND reg.tax_type = $4`,
		returnReference, version, taxpayer, taxType).Scan(&out.PeriodStart, &out.PeriodEnd, &content)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnVersionFacts{}, domain.ErrNotFound
	}
	if err != nil {
		return ReturnVersionFacts{}, fmt.Errorf("read filing return facts for %s/v%d: %w",
			returnReference, version, err)
	}
	fields, err := returnContentFields(content)
	if err != nil {
		return ReturnVersionFacts{}, fmt.Errorf("decode filing return facts for %s/v%d: %w",
			returnReference, version, err)
	}
	if out.DeclaredTurnoverMinor, err = returnMinorField(fields, returnTurnoverField); err != nil {
		return ReturnVersionFacts{}, err
	}
	if out.InputVATMinor, err = returnMinorField(fields, returnInputVATField); err != nil {
		return ReturnVersionFacts{}, err
	}
	if out.OutputVATMinor, err = returnMinorField(fields, returnOutputVATField); err != nil {
		return ReturnVersionFacts{}, err
	}
	return out, nil
}

func returnContentFields(content []byte) (map[string]json.Number, error) {
	if len(content) == 0 {
		return nil, fmt.Errorf("return content is empty")
	}
	var document struct {
		Fields map[string]json.Number `json:"fields"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	return document.Fields, nil
}

func returnMinorField(fields map[string]json.Number, id string) (*int64, error) {
	raw, present := fields[id]
	if !present {
		return nil, nil
	}
	minor, err := raw.Int64()
	if err != nil {
		return nil, fmt.Errorf("return field %s is not a minor amount: %w", id, err)
	}
	return &minor, nil
}
