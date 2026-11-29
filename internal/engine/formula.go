package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/scanner"
	"go/token"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"
)

func expression(source string) (ast.Expr, error) {
	return parseExpression(source, false)
}

func parseExpression(source string, notion bool) (ast.Expr, error) {
	if len(source) == 0 || len(source) > 4096 {
		return nil, fmt.Errorf("公式长度需要在 1–4096 字节之间")
	}
	// Go reserves "if" as a statement keyword. Rewrite tokens (never string
	// contents) into the internal function name before parsing expressions.
	fset := token.NewFileSet()
	file := fset.AddFile("formula", -1, len(source))
	var scan scanner.Scanner
	scan.Init(file, []byte(source), nil, 0)
	var rewritten strings.Builder
	last := 0
	for {
		pos, tok, literal := scan.Scan()
		if tok == token.EOF {
			break
		}
		var replacement string
		if tok == token.IF {
			replacement, literal = "choose", "if"
		} else if notion && tok == token.IDENT {
			switch literal {
			case "or":
				replacement = "||"
			case "and":
				replacement = "&&"
			case "not":
				replacement = "!"
			}
		}
		if replacement != "" {
			offset := file.Offset(pos)
			rewritten.WriteString(source[last:offset])
			rewritten.WriteString(replacement)
			last = offset + len(literal)
		}
	}
	rewritten.WriteString(source[last:])
	n, err := parser.ParseExpr(rewritten.String())
	if err != nil {
		return nil, fmt.Errorf("公式语法错误: %w", err)
	}
	count := 0
	ast.Inspect(n, func(n ast.Node) bool {
		if n != nil {
			count++
		}
		return true
	})
	if count > 256 {
		return nil, fmt.Errorf("公式过于复杂")
	}
	return n, nil
}

func formatExpr(n ast.Expr) string {
	var b bytes.Buffer
	_ = format.Node(&b, token.NewFileSet(), n)
	return b.String()
}

func propertyID(call *ast.CallExpr) (string, bool) {
	fn, ok := call.Fun.(*ast.Ident)
	if !ok || fn.Name != "prop" || len(call.Args) != 1 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	return v, err == nil
}

func bindExpression(source, collectionID string, s *Snapshot) (string, error) {
	n, err := expression(source)
	if err != nil {
		return "", err
	}
	var bindErr error
	ast.Inspect(n, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, ok := propertyID(call)
		if !ok {
			return true
		}
		id := ""
		for _, f := range s.Fields {
			if f.CollectionID == collectionID && f.ID == name {
				id = f.ID
				break
			}
		}
		if id == "" {
			for _, f := range s.Fields {
				if f.CollectionID == collectionID && f.Name == name {
					id = f.ID
					break
				}
			}
		}
		if id == "" {
			bindErr = fmt.Errorf("找不到字段 %q", name)
			return false
		}
		call.Args[0].(*ast.BasicLit).Value = strconv.Quote(id)
		return true
	})
	if bindErr != nil {
		return "", bindErr
	}
	return formatExpr(n), nil
}

func displayExpression(source string, s *Snapshot) string {
	n, err := expression(source)
	if err != nil {
		return source
	}
	ast.Inspect(n, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok {
			if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "choose" {
				fn.Name = "if"
			}
			if id, ok := propertyID(call); ok {
				if f, ok := s.field(id); ok {
					call.Args[0].(*ast.BasicLit).Value = strconv.Quote(f.Name)
				}
			}
		}
		return true
	})
	return formatExpr(n)
}

func validateFields(s *Snapshot) error {
	visiting := map[string]bool{}
	types := map[string]string{}
	var resolve func(string) (string, error)
	resolve = func(id string) (string, error) {
		if t, ok := types[id]; ok {
			return t, nil
		}
		if visiting[id] {
			return "", fmt.Errorf("循环依赖涉及字段 %s", id)
		}
		f, ok := s.field(id)
		if !ok {
			return "", fmt.Errorf("依赖字段 %s 不存在", id)
		}
		visiting[id] = true
		defer delete(visiting, id)
		t := ""
		switch f.Kind {
		case "text", "date":
			t = "string"
		case "number":
			t = "number"
		case "checkbox":
			t = "bool"
		case "relation":
			if !s.collection(f.Config.TargetCollectionID) {
				return "", fmt.Errorf("%s 的目标数据库不存在", f.Name)
			}
			if f.Config.InverseFieldID != "" {
				source, ok := s.field(f.Config.InverseFieldID)
				if !ok || source.Kind != "relation" || source.Config.InverseFieldID != "" || source.CollectionID != f.Config.TargetCollectionID || source.Config.TargetCollectionID != f.CollectionID {
					return "", fmt.Errorf("%s 的反向关联配置无效", f.Name)
				}
				if !f.Config.Multiple {
					return "", fmt.Errorf("反向关联需要允许多条记录")
				}
				if _, err := resolve(source.ID); err != nil {
					return "", err
				}
			}
			t = "list"
		case "rollup":
			relation, ok := s.field(f.Config.RelationFieldID)
			if !ok || relation.Kind != "relation" || relation.CollectionID != f.CollectionID || relation.Config.NotionType != "" {
				return "", fmt.Errorf("%s 需要选择本数据库的关联字段", f.Name)
			}
			if _, err := resolve(relation.ID); err != nil {
				return "", err
			}
			if f.Config.Aggregation == "count" {
				t = "number"
				break
			}
			target, ok := s.field(f.Config.TargetFieldID)
			if !ok || target.CollectionID != relation.Config.TargetCollectionID || target.Config.NotionType != "" {
				return "", fmt.Errorf("%s 的汇总目标字段无效", f.Name)
			}
			targetType, err := resolve(target.ID)
			if err != nil {
				return "", err
			}
			switch f.Config.Aggregation {
			case "sum", "average", "min", "max":
				if targetType != "number" {
					return "", fmt.Errorf("%s 的数值聚合需要数字字段", f.Name)
				}
				t = "number"
			case "collect", "unique":
				t = "list"
			default:
				return "", fmt.Errorf("未知聚合函数 %q", f.Config.Aggregation)
			}
		case "formula":
			n, err := expression(f.Config.Expression)
			if err != nil {
				return "", err
			}
			t, err = infer(n, f.CollectionID, s, resolve)
			if err != nil {
				return "", fmt.Errorf("%s: %w", f.Name, err)
			}
		default:
			return "", fmt.Errorf("不支持的字段类型 %q", f.Kind)
		}
		types[id] = t
		return t, nil
	}
	for _, f := range s.Fields {
		if _, err := resolve(f.ID); err != nil {
			return err
		}
	}
	return nil
}

func infer(n ast.Expr, col string, s *Snapshot, resolve func(string) (string, error)) (string, error) {
	bad := func() (string, error) {
		return "", fmt.Errorf("不支持的表达式或参数类型: %s", formatExpr(n))
	}
	switch v := n.(type) {
	case *ast.ParenExpr:
		return infer(v.X, col, s, resolve)
	case *ast.BasicLit:
		switch v.Kind {
		case token.INT, token.FLOAT:
			if _, err := strconv.ParseFloat(v.Value, 64); err != nil {
				return bad()
			}
			return "number", nil
		case token.STRING:
			if _, err := strconv.Unquote(v.Value); err != nil {
				return bad()
			}
			return "string", nil
		}
		return bad()
	case *ast.Ident:
		switch v.Name {
		case "true", "false":
			return "bool", nil
		case "null":
			return "any", nil
		}
		return bad()
	case *ast.UnaryExpr:
		t, err := infer(v.X, col, s, resolve)
		if err != nil {
			return "", err
		}
		if (v.Op == token.SUB || v.Op == token.ADD) && t == "number" {
			return t, nil
		}
		if v.Op == token.NOT && t == "bool" {
			return t, nil
		}
		return bad()
	case *ast.BinaryExpr:
		a, err := infer(v.X, col, s, resolve)
		if err != nil {
			return "", err
		}
		b, err := infer(v.Y, col, s, resolve)
		if err != nil {
			return "", err
		}
		switch v.Op {
		case token.ADD:
			if a == b && (a == "number" || a == "string") {
				return a, nil
			}
		case token.SUB, token.MUL, token.QUO, token.REM:
			if a == "number" && b == "number" {
				return "number", nil
			}
		case token.EQL, token.NEQ:
			if a == b || a == "any" || b == "any" {
				return "bool", nil
			}
		case token.LSS, token.LEQ, token.GTR, token.GEQ:
			if a == b && (a == "number" || a == "string") {
				return "bool", nil
			}
		case token.LAND, token.LOR:
			if a == "bool" && b == "bool" {
				return "bool", nil
			}
		}
		return bad()
	case *ast.CallExpr:
		fn, ok := v.Fun.(*ast.Ident)
		if !ok {
			return bad()
		}
		if fn.Name == "prop" {
			id, ok := propertyID(v)
			if !ok {
				return bad()
			}
			f, ok := s.field(id)
			if !ok || f.CollectionID != col {
				return "", fmt.Errorf("属性引用不存在或属于其他数据库")
			}
			if f.Config.NotionType != "" {
				return "", fmt.Errorf("Notion 来源字段尚不能参与本地公式计算")
			}
			return resolve(id)
		}
		args := []string{}
		for _, arg := range v.Args {
			t, err := infer(arg, col, s, resolve)
			if err != nil {
				return "", err
			}
			args = append(args, t)
		}
		switch fn.Name {
		case "if", "choose":
			if len(args) == 3 && args[0] == "bool" {
				if args[1] == args[2] {
					return args[1], nil
				}
				if args[1] == "any" {
					return args[2], nil
				}
				if args[2] == "any" {
					return args[1], nil
				}
			}
		case "empty":
			if len(args) == 1 {
				return "bool", nil
			}
		case "round", "abs":
			if len(args) == 1 && args[0] == "number" {
				return "number", nil
			}
		case "concat":
			if len(args) > 0 {
				for _, t := range args {
					if t == "list" {
						return bad()
					}
				}
				return "string", nil
			}
		case "today", "now":
			if len(args) == 0 {
				return "string", nil
			}
		}
		return bad()
	}
	return bad()
}

type evaluator struct {
	s              *Snapshot
	now            time.Time
	memo           map[string]Cell
	active         map[string]bool
	expressions    map[string]ast.Expr
	notionProperty func(string) (any, error)
}

func newEvaluator(s *Snapshot, now time.Time) *evaluator {
	return &evaluator{s: s, now: now, memo: map[string]Cell{}, active: map[string]bool{}, expressions: map[string]ast.Expr{}}
}

func (e *evaluator) related(recordID string, f Field) []string {
	ids := []string{}
	for _, edge := range e.s.Edges {
		if f.Config.InverseFieldID != "" {
			if edge.FieldID == f.Config.InverseFieldID && edge.TargetID == recordID {
				ids = append(ids, edge.SourceID)
			}
		} else if edge.FieldID == f.ID && edge.SourceID == recordID {
			ids = append(ids, edge.TargetID)
		}
	}
	return ids
}

func (e *evaluator) cell(recordID, fieldID string) Cell {
	key := recordID + ":" + fieldID
	if c, ok := e.memo[key]; ok {
		return c
	}
	if e.active[key] {
		return Cell{Error: "循环计算依赖"}
	}
	e.active[key] = true
	defer delete(e.active, key)
	value, err := e.compute(recordID, fieldID)
	if n, ok := value.(float64); ok && (math.IsNaN(n) || math.IsInf(n, 0)) {
		err = fmt.Errorf("计算结果超出有限数值范围")
	}
	c := Cell{Value: value}
	if err != nil {
		c.Value = nil
		c.Error = err.Error()
	}
	e.memo[key] = c
	return c
}

func (e *evaluator) compute(recordID, fieldID string) (any, error) {
	f, ok := e.s.field(fieldID)
	if !ok {
		return nil, fmt.Errorf("字段不存在")
	}
	switch f.Kind {
	case "relation":
		return e.related(recordID, f), nil
	case "formula":
		n, ok := e.expressions[f.ID]
		if !ok {
			var err error
			n, err = expression(f.Config.Expression)
			if err != nil {
				return nil, err
			}
			e.expressions[f.ID] = n
		}
		return e.eval(n, recordID)
	case "rollup":
		relation, ok := e.s.field(f.Config.RelationFieldID)
		if !ok {
			return nil, fmt.Errorf("关联字段不存在")
		}
		ids := e.related(recordID, relation)
		if f.Config.Aggregation == "count" {
			return float64(len(ids)), nil
		}
		values := []any{}
		for _, id := range ids {
			c := e.cell(id, f.Config.TargetFieldID)
			if c.Error != "" {
				return nil, fmt.Errorf("关联记录计算失败: %s", c.Error)
			}
			if c.Value != nil {
				values = append(values, c.Value)
			}
		}
		if f.Config.Aggregation == "collect" {
			return values, nil
		}
		if f.Config.Aggregation == "unique" {
			result := []any{}
			seen := map[string]bool{}
			for _, v := range values {
				raw, _ := json.Marshal(v)
				if !seen[string(raw)] {
					result = append(result, v)
					seen[string(raw)] = true
				}
			}
			return result, nil
		}
		if len(values) == 0 {
			if f.Config.Aggregation == "sum" {
				return float64(0), nil
			}
			return nil, nil
		}
		sum := float64(0)
		min, max := math.Inf(1), math.Inf(-1)
		for _, v := range values {
			n, ok := v.(float64)
			if !ok {
				return nil, fmt.Errorf("聚合值不是数字")
			}
			sum += n
			min = math.Min(min, n)
			max = math.Max(max, n)
		}
		switch f.Config.Aggregation {
		case "sum":
			return sum, nil
		case "average":
			return sum / float64(len(values)), nil
		case "min":
			return min, nil
		case "max":
			return max, nil
		}
		return nil, fmt.Errorf("未知聚合")
	default:
		return e.s.Values[recordID][fieldID], nil
	}
}

func (e *evaluator) eval(n ast.Expr, rid string) (any, error) {
	switch v := n.(type) {
	case *ast.ParenExpr:
		return e.eval(v.X, rid)
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			return strconv.Unquote(v.Value)
		}
		return strconv.ParseFloat(v.Value, 64)
	case *ast.Ident:
		switch v.Name {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		}
	case *ast.UnaryExpr:
		x, err := e.eval(v.X, rid)
		if err != nil {
			return nil, err
		}
		if v.Op == token.NOT {
			if b, ok := x.(bool); ok {
				return !b, nil
			}
		} else if number, ok := formulaNumber(x); ok {
			if v.Op == token.SUB {
				return -number, nil
			}
			return number, nil
		}
		return nil, fmt.Errorf("空值或类型不匹配，请使用 empty() 判断")
	case *ast.BinaryExpr:
		a, err := e.eval(v.X, rid)
		if err != nil {
			return nil, err
		}
		if v.Op == token.LAND && a == false {
			return false, nil
		}
		if v.Op == token.LOR && a == true {
			return true, nil
		}
		b, err := e.eval(v.Y, rid)
		if err != nil {
			return nil, err
		}
		if v.Op == token.EQL {
			return reflect.DeepEqual(a, b), nil
		}
		if v.Op == token.NEQ {
			return !reflect.DeepEqual(a, b), nil
		}
		if x, ok := a.(bool); ok {
			if y, ok := b.(bool); ok {
				if v.Op == token.LAND {
					return x && y, nil
				}
				if v.Op == token.LOR {
					return x || y, nil
				}
			}
		}
		if x, ok := a.(string); ok {
			if y, ok := b.(string); ok {
				switch v.Op {
				case token.ADD:
					return x + y, nil
				case token.LSS:
					return x < y, nil
				case token.LEQ:
					return x <= y, nil
				case token.GTR:
					return x > y, nil
				case token.GEQ:
					return x >= y, nil
				}
			}
		}
		x, ok := formulaNumber(a)
		y, ok2 := formulaNumber(b)
		if !ok || !ok2 {
			return nil, fmt.Errorf("空值或类型不匹配，请使用 empty() 判断")
		}
		switch v.Op {
		case token.ADD:
			return x + y, nil
		case token.SUB:
			return x - y, nil
		case token.MUL:
			return x * y, nil
		case token.QUO:
			if y == 0 {
				return nil, fmt.Errorf("除数不能为零")
			}
			return x / y, nil
		case token.REM:
			if y == 0 {
				return nil, fmt.Errorf("除数不能为零")
			}
			return math.Mod(x, y), nil
		case token.LSS:
			return x < y, nil
		case token.LEQ:
			return x <= y, nil
		case token.GTR:
			return x > y, nil
		case token.GEQ:
			return x >= y, nil
		}
	case *ast.CallExpr:
		fn, ok := v.Fun.(*ast.Ident)
		if !ok {
			return nil, fmt.Errorf("不支持的函数")
		}
		if fn.Name == "prop" {
			id, ok := propertyID(v)
			if !ok {
				return nil, fmt.Errorf("属性参数无效")
			}
			if e.notionProperty != nil {
				return e.notionProperty(id)
			}
			c := e.cell(rid, id)
			if c.Error != "" {
				return nil, fmt.Errorf("依赖字段错误: %s", c.Error)
			}
			return c.Value, nil
		}
		if (fn.Name == "if" || fn.Name == "choose") && len(v.Args) == 3 {
			condition, err := e.eval(v.Args[0], rid)
			if err != nil {
				return nil, err
			}
			b, ok := condition.(bool)
			if !ok {
				return nil, fmt.Errorf("if 条件需要布尔值")
			}
			if b {
				return e.eval(v.Args[1], rid)
			}
			return e.eval(v.Args[2], rid)
		}
		args := []any{}
		for _, arg := range v.Args {
			value, err := e.eval(arg, rid)
			if err != nil {
				return nil, err
			}
			args = append(args, value)
		}
		switch fn.Name {
		case "today":
			return e.now.Format("2006-01-02"), nil
		case "now":
			return e.now.Format(time.RFC3339), nil
		case "empty":
			if len(args) == 1 {
				if args[0] == nil {
					return true, nil
				}
				if _, missingNumber := args[0].(NotionEmptyNumber); missingNumber {
					return true, nil
				}
				val := reflect.ValueOf(args[0])
				if e.notionProperty != nil && val.Kind() == reflect.Float64 {
					return val.Float() == 0, nil
				}
				return (val.Kind() == reflect.String || val.Kind() == reflect.Slice) && val.Len() == 0, nil
			}
		case "round", "abs":
			if len(args) == 1 {
				if x, ok := args[0].(float64); ok {
					if fn.Name == "round" {
						if e.notionProperty != nil {
							return math.Floor(x + .5), nil
						}
						return math.Round(x), nil
					}
					return math.Abs(x), nil
				}
			}
		case "concat":
			var b strings.Builder
			for _, arg := range args {
				if arg != nil {
					fmt.Fprint(&b, arg)
				}
			}
			return b.String(), nil
		}
		if e.notionProperty != nil {
			return evalNotionFunction(fn.Name, args)
		}
	}
	return nil, fmt.Errorf("不支持的表达式或参数类型")
}
