package engine

import (
	"errors"
	"fmt"
	"go/ast"
	"math"
	"strconv"
)

// NotionFormula covers the source expressions that can be checked against
// captured values. The original expression and source result remain intact.
type NotionFormula struct {
	expr      ast.Expr
	UsesClock bool
}

// NotionEmptyNumber preserves the difference between a blank number property
// and an absent source value. Arithmetic treats the blank numeric input as zero.
type NotionEmptyNumber struct{}

func formulaNumber(value any) (float64, bool) {
	if _, empty := value.(NotionEmptyNumber); empty {
		return 0, true
	}
	n, ok := value.(float64)
	return n, ok
}

func CompileNotionFormula(source string) (NotionFormula, error) {
	expr, err := parseExpression(source, true)
	if err != nil {
		return NotionFormula{}, err
	}
	formula := NotionFormula{expr: expr}
	ast.Inspect(expr, func(n ast.Node) bool {
		switch node := n.(type) {
		case nil, *ast.BasicLit, *ast.Ident, *ast.ParenExpr, *ast.UnaryExpr, *ast.BinaryExpr:
			return true
		case *ast.CallExpr:
			fn, ok := node.Fun.(*ast.Ident)
			if !ok {
				break
			}
			switch fn.Name {
			case "prop", "choose", "empty", "round", "ceil", "floor", "format", "substring":
				return true
			case "now", "today", "hour", "dateBetween":
				formula.UsesClock = true
				return true
			}
		}
		err = errors.New("尚不支持的 Notion 公式表达式")
		return false
	})
	return formula, err
}

func (f NotionFormula) Evaluate(property func(string) (any, error)) (any, error) {
	if f.UsesClock || f.expr == nil || property == nil {
		return nil, errors.New("公式需要来源计算时刻或缺少属性")
	}
	eval := evaluator{notionProperty: property}
	result, err := eval.eval(f.expr, "")
	if _, empty := result.(NotionEmptyNumber); empty {
		return nil, err
	}
	if number, ok := result.(float64); ok && (math.IsNaN(number) || math.IsInf(number, 0)) {
		return nil, errors.New("计算结果超出有限数值范围")
	}
	return result, err
}

func evalNotionFunction(name string, args []any) (any, error) {
	switch name {
	case "ceil", "floor", "format":
		if len(args) == 1 {
			if number, ok := args[0].(float64); ok {
				switch name {
				case "ceil":
					return math.Ceil(number), nil
				case "floor":
					return math.Floor(number), nil
				default:
					return strconv.FormatFloat(number, 'f', -1, 64), nil
				}
			}
			if name == "format" {
				switch value := args[0].(type) {
				case string, bool:
					return fmt.Sprint(value), nil
				}
			}
		}
	case "substring":
		if len(args) == 3 {
			value, ok := args[0].(string)
			if start, startOK := args[1].(float64); ok && startOK {
				if end, endOK := args[2].(float64); endOK {
					runes := []rune(value)
					lo := int(max(0, min(float64(len(runes)), start)))
					hi := int(max(0, min(float64(len(runes)), end)))
					return string(runes[min(lo, hi):max(lo, hi)]), nil
				}
			}
		}
	}
	return nil, fmt.Errorf("尚不支持的 Notion 公式参数或函数 %s", name)
}
