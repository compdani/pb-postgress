package search

import (
	"strings"
	"unicode/utf8"

	"github.com/ganigeorgiev/fexpr"
)

// staticOperand is an operand whose value doesn't depend on the searched rows.
type staticOperand struct {
	value any  // nil, string or bool
	bound bool // whether it is a query parameter (true) or an SQL keyword (false)
}

// EvalStatic evaluates the filter without a database, if possible.
//
// The resolve function must return the value of the provided identifier exactly
// as the parameter that a [FieldResolver] would have bound for it (nil for NULL),
// or false if the identifier is not static.
//
// ok is false if the filter must be evaluated by the database. To guarantee that the
// result is always the same as the database one, this is the case for everything other than
// = and != comparisons, joined with && and ||, between:
//   - text or null operands
//   - a bool identifier or keyword and a bool keyword
//
// (e.g. functions, macros, numbers and the comparisons that PostgreSQL may reject)
func (f FilterData) EvalStatic(resolve func(identifier string) (value any, ok bool)) (result bool, ok bool) {
	groups, err := parseFilter(string(f), DefaultFilterExprLimit)
	if err != nil {
		return false, false
	}

	remaining := DefaultFilterExprLimit

	return evalStaticGroups(groups, resolve, &remaining)
}

// evalStaticGroups evaluates all groups, even if the result is already known, because
// a single invalid expression is enough for the database to reject the entire query.
func evalStaticGroups(
	groups []fexpr.ExprGroup,
	resolve func(string) (any, bool),
	remaining *int,
) (result bool, ok bool) {
	if len(groups) == 0 {
		return false, false
	}

	// the groups are joined in a flat SQL expression where AND has higher
	// precedence than OR, aka. "a || b && c" is "a || (b && c)"
	and := true
	for i, group := range groups {
		var current bool

		switch item := group.Item.(type) {
		case fexpr.Expr:
			if *remaining <= 0 {
				return false, false
			}
			*remaining--
			current, ok = evalStaticExpr(item, resolve)
		case fexpr.ExprGroup:
			current, ok = evalStaticGroups([]fexpr.ExprGroup{item}, resolve, remaining)
		case []fexpr.ExprGroup:
			current, ok = evalStaticGroups(item, resolve, remaining)
		default:
			ok = false
		}
		if !ok {
			return false, false
		}

		if i > 0 && group.Join == fexpr.JoinOr {
			result = result || and
			and = current
		} else {
			and = and && current
		}
	}

	return result || and, true
}

// evalStaticExpr must be kept in sync with resolveEqualExprRaw.
func evalStaticExpr(expr fexpr.Expr, resolve func(string) (any, bool)) (result bool, ok bool) {
	if expr.Op != fexpr.SignEq && expr.Op != fexpr.SignNeq {
		return false, false
	}

	left, ok := resolveStaticOperand(expr.Left, resolve)
	if !ok {
		return false, false
	}

	right, ok := resolveStaticOperand(expr.Right, resolve)
	if !ok {
		return false, false
	}

	var equal bool

	leftBool, isLeftBool := left.value.(bool)
	rightBool, isRightBool := right.value.(bool)
	switch {
	case isLeftBool && isRightBool:
		if left.bound && right.bound {
			return false, false // compared as parameters of unknown type
		}
		equal = leftBool == rightBool
	case isLeftBool || isRightBool:
		return false, false // not a valid boolean comparison
	default:
		// null and empty string are the same
		leftText, _ := left.value.(string)
		rightText, _ := right.value.(string)
		equal = leftText == rightText
	}

	return equal == (expr.Op == fexpr.SignEq), true
}

func resolveStaticOperand(token fexpr.Token, resolve func(string) (any, bool)) (staticOperand, bool) {
	operand := staticOperand{bound: true}

	switch token.Type {
	case fexpr.TokenText:
		operand.value = token.Literal
	case fexpr.TokenIdentifier:
		switch token.Literal {
		// note: only the lowercase variants are reserved, aka. "True" could be a field name
		case "null":
			return staticOperand{}, true
		case "true", "false":
			return staticOperand{value: token.Literal == "true"}, true
		}

		var ok bool
		if operand.value, ok = resolve(token.Literal); !ok {
			return staticOperand{}, false
		}
	default:
		return staticOperand{}, false
	}

	switch v := operand.value.(type) {
	case nil, bool:
		return operand, true
	case string:
		// PostgreSQL rejects the other texts
		return operand, utf8.ValidString(v) && !strings.Contains(v, "\x00")
	default:
		return staticOperand{}, false
	}
}
