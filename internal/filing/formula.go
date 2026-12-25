package filing

import (
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

// FormulaDefinition converts a pack return definition into the pure formula
// evaluator's definition. It copies slices and maps so evaluation cannot
// mutate validated pack data.
func FormulaDefinition(def countrypack.ReturnDefinition) formula.Definition {
	fields := make([]formula.Field, 0, len(def.Fields))
	for _, field := range def.Fields {
		fields = append(fields, formula.Field{ID: field.ID, Type: field.Type})
	}
	computations := make([]formula.Computation, 0, len(def.Computations))
	for _, comp := range def.Computations {
		computations = append(computations, formula.Computation{
			Target:       comp.Target,
			Kind:         comp.Kind,
			Inputs:       append([]string(nil), comp.Inputs...),
			RateTable:    comp.RateTable,
			BracketTable: comp.BracketTable,
			Min:          comp.Min,
			Max:          comp.Max,
		})
	}
	validations := make([]formula.ValidationRule, 0, len(def.Validations))
	for _, rule := range def.Validations {
		validations = append(validations, formula.ValidationRule{
			Kind:             rule.Kind,
			Mode:             rule.Mode,
			Tier:             rule.Tier,
			Reason:           rule.Reason,
			Pointer:          rule.Pointer,
			Target:           rule.Target,
			Tolerance:        rule.Tolerance,
			Left:             rule.Left,
			Operator:         rule.Operator,
			Right:            rule.Right,
			Value:            rule.Value,
			Schedule:         rule.Schedule,
			Column:           rule.Column,
			Name:             rule.Name,
			Expression:       rule.Expression,
			Visibility:       rule.Visibility,
			Periods:          rule.Periods,
			SourceReturnType: rule.SourceReturnType,
			SourceField:      rule.SourceField,
			Guard:            rule.Compiled,
		})
	}
	rateTables := make(map[string]formula.RateTable, len(def.RateTables))
	for name, table := range def.RateTables {
		rows := make([]formula.RateRow, 0, len(table.Rows))
		for _, row := range table.Rows {
			rows = append(rows, formula.RateRow{From: row.From, Until: row.Until, Rate: row.Rate})
		}
		rateTables[name] = formula.RateTable{Rows: rows}
	}
	bracketTables := make(map[string]formula.BracketTable, len(def.BracketTables))
	for name, table := range def.BracketTables {
		rows := make([]formula.BracketRow, 0, len(table.Rows))
		for _, row := range table.Rows {
			bands := make([]formula.BracketBand, 0, len(row.Bands))
			for _, band := range row.Bands {
				bands = append(bands, formula.BracketBand{UpTo: band.UpTo, Rate: band.Rate})
			}
			rows = append(rows, formula.BracketRow{From: row.From, Until: row.Until, Bands: bands})
		}
		bracketTables[name] = formula.BracketTable{Rows: rows}
	}
	return formula.Definition{
		Fields:        fields,
		Computations:  computations,
		Validations:   validations,
		RateTables:    rateTables,
		BracketTables: bracketTables,
	}
}
