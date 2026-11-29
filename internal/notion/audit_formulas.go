package notion

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"ownbase/internal/engine"
)

type FormulaCheck struct {
	FieldID     string   `json:"field_id"`
	Status      string   `json:"status"`
	Records     int      `json:"records"`
	Matched     int      `json:"matched"`
	Mismatched  []string `json:"mismatched_record_ids,omitempty"`
	EvalErrors  []string `json:"evaluation_error_record_ids,omitempty"`
	Unavailable int      `json:"unavailable"`
}

var errFormulaInput = errors.New("公式输入缺失、读取未完成或类型尚未支持")

func checkFormulas(ctx context.Context, seed engine.NotionSeed) ([]FormulaCheck, error) {
	definitions := make(map[string]json.RawMessage)
	for _, object := range seed.Objects {
		if object.Kind == "field" {
			definitions[object.ID] = object.JSON
		}
	}
	records := make(map[string][]string)
	for _, record := range seed.Records {
		records[record.CollectionID] = append(records[record.CollectionID], record.ID)
	}
	collectionFields := make(map[string]map[string]engine.Field)
	for _, field := range seed.Fields {
		if collectionFields[field.CollectionID] == nil {
			collectionFields[field.CollectionID] = make(map[string]engine.Field)
		}
		collectionFields[field.CollectionID][field.Name] = field
	}
	cells := make(map[string]map[string]engine.ImportedCell)
	for _, cell := range seed.Cells {
		if cells[cell.RecordID] == nil {
			cells[cell.RecordID] = make(map[string]engine.ImportedCell)
		}
		cells[cell.RecordID][cell.FieldID] = cell
	}
	checks := []FormulaCheck{}
	for _, field := range seed.Fields {
		if field.Config.NotionType != "formula" {
			continue
		}
		var definition struct {
			Formula struct{ Expression string } `json:"formula"`
		}
		_ = json.Unmarshal(definitions[field.ID], &definition)
		check := FormulaCheck{FieldID: field.ID, Status: "source_input_comparison", Records: len(records[field.CollectionID])}
		formula, err := engine.CompileNotionFormula(definition.Formula.Expression)
		switch {
		case definition.Formula.Expression == "":
			check.Status = "definition_missing"
		case err != nil:
			check.Status = "syntax_unsupported"
		case formula.UsesClock:
			check.Status = "clock_dependent"
		default:
			for _, id := range records[field.CollectionID] {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				check.compare(formula, id, collectionFields[field.CollectionID], cells[id])
			}
		}
		checks = append(checks, check)
	}
	return checks, nil
}

func (c *FormulaCheck) compare(formula engine.NotionFormula, id string, fields map[string]engine.Field, cells map[string]engine.ImportedCell) {
	expected, err := formulaValue("formula", cells[c.FieldID])
	if err != nil {
		c.Unavailable++
		return
	}
	actual, err := formula.Evaluate(func(name string) (any, error) {
		field, found := fields[name]
		if !found {
			return nil, errFormulaInput
		}
		return formulaValue(field.Config.NotionType, cells[field.ID])
	})
	switch {
	case errors.Is(err, errFormulaInput):
		c.Unavailable++
	case err != nil:
		c.EvalErrors = append(c.EvalErrors, id)
	case !reflect.DeepEqual(expected, actual):
		c.Mismatched = append(c.Mismatched, id)
	default:
		c.Matched++
	}
}

func formulaValue(kind string, cell engine.ImportedCell) (any, error) {
	if cell.Status != "captured" {
		return nil, errFormulaInput
	}
	raw := cell.Display
	switch kind {
	case "number":
		raw = cell.Source
	case "formula", "rollup":
		var result map[string]json.RawMessage
		var output string
		if json.Unmarshal(cell.Source, &result) != nil || json.Unmarshal(result["type"], &output) != nil {
			return nil, errFormulaInput
		}
		switch output {
		case "number", "boolean", "string":
			raw = result[output]
		default:
			return nil, errFormulaInput
		}
	case "checkbox", "select", "status", "rich_text", "title":
	default:
		return nil, errFormulaInput
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return nil, errFormulaInput
	}
	if kind == "number" && value == nil {
		return engine.NotionEmptyNumber{}, nil
	}
	if number, ok := value.(float64); ok && (number <= -9007199254740992 || number >= 9007199254740992) {
		return nil, errFormulaInput
	}
	return value, nil
}
