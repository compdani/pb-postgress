package core

import (
	"slices"
	"sync/atomic"
	"unicode/utf8"

	"github.com/compdani/pb-postgress/tools/plainjson"
)

func init() {
	plainjson.Register((*Record).PublicExport)

	// see also Record.MarshalJSON
	plainjson.RegisterAppender(appendRecord)
	plainjson.RegisterAppender(func(dst []byte, record Record, nested plainjson.Nested) ([]byte, error) {
		return appendRecord(dst, &record, nested)
	})
}

// fieldGetter specifies how to read the value of a collection field.
type fieldGetter int

const (
	fieldGetterRaw      fieldGetter = iota // same as Record.GetRaw(name)
	fieldGetterPassword                    // the plain password
	fieldGetterCustom                      // could be also a getter for other fields
)

// fieldGetterOf returns the getter of field.
//
// The builtin getters never match the name of another field because the extra
// ones contain a modifier (e.g. "name:unsaved") that is not a valid field name.
func fieldGetterOf(field Field) fieldGetter {
	switch field.(type) {
	// note: listed explicitly to avoid the slower interface check
	case *TextField, *NumberField, *BoolField, *DateField, *AutodateField, *EmailField, *URLField,
		*EditorField, *SelectField, *RelationField, *JSONField, *GeoPointField, *FileField:
		return fieldGetterRaw
	case *PasswordField:
		return fieldGetterPassword
	case GetterFinder:
		return fieldGetterCustom
	default:
		return fieldGetterRaw
	}
}

// hiddenValue marks a field value that is not part of the public record export.
type hiddenValue struct{}

// publicVisibility holds everything that determines which parts of a record are exported.
type publicVisibility struct {
	custom        map[string]bool // snapshot of the custom flags (nil if there are none)
	isAuth        bool
	isEmailHidden bool
}

func (record *Record) publicVisibility() publicVisibility {
	v := publicVisibility{isAuth: record.collection.IsAuth()}
	if record.customVisibility.Length() > 0 {
		v.custom = record.customVisibility.GetAll()
	}
	if v.isAuth {
		v.isEmailHidden = !record.ignoreEmailVisibility && !record.GetBool(FieldNameEmailVisibility)
	}
	return v
}

// isFieldVisible reports whether a collection field must be exported.
func (v *publicVisibility) isFieldVisible(field Field, name string) bool {
	if v.isAuth && v.isAlwaysHidden(name) {
		return false
	}
	if state, ok := v.custom[name]; ok {
		return state
	}
	return !field.GetHidden()
}

// isExtraVisible reports whether a key that is not a collection field must be exported.
func (v *publicVisibility) isExtraVisible(name string) bool {
	state, ok := v.custom[name]
	return !ok || state
}

// isAlwaysHidden reports whether name is an auth
// record key that is hidden no matter of its custom flag.
func (v *publicVisibility) isAlwaysHidden(name string) bool {
	switch name {
	case FieldNamePassword, FieldNameTokenKey:
		return true
	case FieldNameEmail:
		return v.isEmailHidden
	default:
		return false
	}
}

// publicFields is the destination of the exported collection fields.
//
// It is either a map with the values by field name, or
// a slice with the values by field index if the map is nil.
type publicFields struct {
	byName  map[string]any
	byIndex []any
}

// note: a plain method and not a callback because it is inlined
func (f *publicFields) set(i int, name string, value any) {
	if f.byName != nil {
		f.byName[name] = value
	} else {
		f.byIndex[i] = value
	}
}

// loadPublicFields loads into result the value of each exported
// collection field (the other ones are left unchanged).
//
// The record data is locked only once.
func (record *Record) loadPublicFields(visibility *publicVisibility, result publicFields) {
	fields := record.collection.Fields

	// whether the common "return !field.GetHidden()" case is enough
	isPlain := !visibility.isAuth && visibility.custom == nil

	// the fields whose value cannot be read directly from the record data
	hasOwnGetter, hasCustomGetter := false, false

	record.data.View(func(data map[string]any) {
		for i, field := range fields {
			getter := fieldGetterOf(field)
			name := field.GetName()

			if getter != fieldGetterRaw || name == FieldNameExpand {
				hasOwnGetter = true
				hasCustomGetter = hasCustomGetter || getter == fieldGetterCustom
				continue
			}

			if isPlain {
				if field.GetHidden() {
					continue
				}
			} else if !visibility.isFieldVisible(field, name) {
				continue
			}

			if name == FieldNameId {
				result.set(i, name, record.Id)
			} else if v, ok := data[name]; ok {
				result.set(i, name, v)
			} else {
				result.set(i, name, record.originalData[name])
			}
		}
	})

	if !hasOwnGetter {
		return
	}

	// note: the getters use the record so they must be called without a lock
	for i, field := range fields {
		name := field.GetName()

		// a custom getter could be also for any of the already processed fields
		if !hasCustomGetter && fieldGetterOf(field) == fieldGetterRaw && name != FieldNameExpand {
			continue
		}

		if visibility.isFieldVisible(field, name) {
			result.set(i, name, record.getFieldValue(field, !hasCustomGetter))
		}
	}
}

// -------------------------------------------------------------------

// the indexes of the exported keys that are not collection fields
const (
	exportIndexCollectionId = -1 - iota
	exportIndexCollectionName
	exportIndexExpand
)

// exportOrder holds the record export keys sorted in the same way as in the json object.
type exportOrder struct {
	keys []exportKey
}

type exportKey struct {
	name  string
	json  string // the encoded key, including the ":" delimiter
	index int    // the index of the collection field or one of the exportIndex* constants
}

// newExportOrder returns nil if the export keys are not unique or cannot be sorted.
func newExportOrder(fields FieldsList) *exportOrder {
	keys := make([]exportKey, 0, len(fields)+3)
	keys = append(
		keys,
		exportKey{name: FieldNameCollectionId, index: exportIndexCollectionId},
		exportKey{name: FieldNameCollectionName, index: exportIndexCollectionName},
		exportKey{name: FieldNameExpand, index: exportIndexExpand},
	)
	for i, field := range fields {
		keys = append(keys, exportKey{name: field.GetName(), index: i})
	}

	slices.SortFunc(keys, func(a, b exportKey) int {
		if a.name < b.name {
			return -1
		}
		if a.name > b.name {
			return 1
		}
		return 0
	})

	var nested plainjson.Nested
	for i := range keys {
		if (i > 0 && keys[i].name == keys[i-1].name) || !utf8.ValidString(keys[i].name) {
			return nil
		}
		keys[i].json = string(append(nested.AppendString(nil, keys[i].name), ':'))
	}

	return &exportOrder{keys}
}

// isFor reports whether the order is valid for the
// provided fields (they could be modified at any time).
func (o *exportOrder) isFor(fields FieldsList) bool {
	if len(o.keys) != len(fields)+3 {
		return false
	}

	// note: the names are unique so it is enough to check that all of them match
	for i := range o.keys {
		if k := &o.keys[i]; k.index >= 0 && fields[k.index].GetName() != k.name {
			return false
		}
	}

	return true
}

// sharedExportOrder is the lazy loaded export order of records from the same collection.
type sharedExportOrder struct {
	current atomic.Pointer[exportOrder]
}

func (s *sharedExportOrder) get(fields FieldsList) *exportOrder {
	if s == nil {
		return newExportOrder(fields)
	}

	order := s.current.Load()
	if order == nil || !order.isFor(fields) {
		if order = newExportOrder(fields); order != nil {
			s.current.Store(order)
		}
	}

	return order
}

// appendRecord appends the same json as json.Marshal(record.PublicExport())
// but without creating and sorting the intermediate map.
func appendRecord(dst []byte, record *Record, nested plainjson.Nested) ([]byte, error) {
	var order *exportOrder
	if !record.exportCustomData {
		order = record.exportOrder.get(record.collection.Fields)
	}
	if order == nil {
		return nested.Append(dst, record.PublicExport())
	}

	visibility := record.publicVisibility()

	// the size is arbitrary and large enough for most of the collections
	var buf [32]any
	values := buf[:]
	if total := len(record.collection.Fields); total > len(buf) {
		values = make([]any, total)
	}
	for i := range record.collection.Fields {
		values[i] = hiddenValue{}
	}
	record.loadPublicFields(&visibility, publicFields{byIndex: values})

	var err error

	dst = append(dst, '{')
	start := len(dst)
	for i := range order.keys {
		key := &order.keys[i]

		var value any
		switch key.index {
		case exportIndexCollectionId, exportIndexCollectionName, exportIndexExpand:
			if !visibility.isExtraVisible(key.name) {
				continue
			}
			switch key.index {
			case exportIndexCollectionId:
				value = record.collection.Id
			case exportIndexCollectionName:
				value = record.collection.Name
			default:
				if record.expand == nil {
					continue
				}
				value = record.expand.GetAll()
			}
		default:
			value = values[key.index]
			if _, ok := value.(hiddenValue); ok {
				continue
			}
		}

		if len(dst) > start {
			dst = append(dst, ',')
		}
		dst = append(dst, key.json...)
		if dst, err = nested.Append(dst, value); err != nil {
			return dst, err
		}
	}

	return append(dst, '}'), nil
}
