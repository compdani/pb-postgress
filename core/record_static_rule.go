package core

import (
	"strings"

	"github.com/compdani/pb-postgress/tools/search"
)

// EvalStaticRule evaluates a collection API rule without
// a database query if it depends only on the request, for example:
//
//	@request.auth.id != "" && @request.auth.verified = true
//
// ok is false if the result cannot be guaranteed to be the same as the
// database one, in which case the rule has to be checked with a query as usual.
//
// Only @request.context, @request.method and the @request.auth.* system fields that
// are resolved without a join are supported (see also [search.FilterData.EvalStatic]).
//
// Note that it evaluates only the rule expression, aka. it is responsibility of the
// caller to check for superusers and for nil (superusers only) or empty (public) rule.
func EvalStaticRule(collection *Collection, rule string, requestInfo *RequestInfo) (result bool, ok bool) {
	if collection == nil || requestInfo == nil {
		return false, false
	}

	return search.FilterData(rule).EvalStatic(func(identifier string) (any, bool) {
		return staticRequestValue(collection, identifier, requestInfo)
	})
}

// staticRequestValue must be kept in sync with runner.processRequestAuthField
// and RecordFieldResolver.resolveStaticRequestField.
func staticRequestValue(collection *Collection, identifier string, requestInfo *RequestInfo) (any, bool) {
	name := identifier[strings.LastIndexByte(identifier, '.')+1:]

	// the request value is converted to a number if there is a number field with the same name
	if f := collection.Fields.GetByName(name); f != nil && f.Type() == FieldTypeNumber {
		return nil, false
	}

	switch identifier {
	case "@request.context":
		return requestInfo.Context, true
	case "@request.method":
		return requestInfo.Method, true
	}

	if _, ok := plainRequestAuthFields[identifier]; !ok {
		return nil, false
	}

	auth := requestInfo.Auth
	if auth == nil || auth.Collection() == nil {
		return nil, true
	}

	switch name {
	case FieldNameCollectionId, FieldNameCollectionName:
		// could be excluded from the exported auth data
		if auth.customVisibility.Length() > 0 {
			if _, ok := auth.customVisibility.GetOk(name); ok {
				return nil, false
			}
		}
		if name == FieldNameCollectionId {
			return auth.Collection().Id, true
		}
		return auth.Collection().Name, true
	default:
		field := auth.Collection().Fields.GetByName(name)
		if field == nil {
			return nil, false
		}

		value := auth.Get(name)

		switch field.Type() {
		case FieldTypeText, FieldTypeEmail:
			_, ok := value.(string)
			return value, ok
		case FieldTypeBool:
			_, ok := value.(bool)
			return value, ok
		default:
			return nil, false
		}
	}
}
