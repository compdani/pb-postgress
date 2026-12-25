package core

import (
	"fmt"
	"regexp"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/tools/dbutils"
	"github.com/compdani/pb-postgress/tools/inflector"
	"github.com/compdani/pb-postgress/tools/list"
	"github.com/compdani/pb-postgress/tools/routine"
	"golang.org/x/sync/errgroup"
)

// ExpandFetchFunc defines the function that is used to fetch the expanded relation records.
//
// relField is the expanded relation field. For back-relations it is a
// "fake" field constructed only for the expand (its CollectionId points to
// the back-related collection and Hidden mirrors the back-relation field).
type ExpandFetchFunc func(relField *RelationField, relIds []string) ([]*Record, error)

// ExpandRecord expands the relations of a single Record model.
//
// If optFetchFunc is not set, then a default function will be used
// that returns all relation records.
//
// Returns a map with the failed expand parameters and their errors.
func (app *BaseApp) ExpandRecord(record *Record, expands []string, optFetchFunc ExpandFetchFunc) map[string]error {
	return app.ExpandRecords([]*Record{record}, expands, optFetchFunc)
}

// ExpandRecords expands the relations of the provided Record models list.
//
// If optFetchFunc is not set, then a default function will be used
// that returns all relation records.
//
// Returns a map with the failed expand parameters and their errors.
func (app *BaseApp) ExpandRecords(records []*Record, expands []string, optFetchFunc ExpandFetchFunc) map[string]error {
	// note: a custom fetch func is not expected to be safe for concurrent use (e.g. the JSVM ones)
	return app.expandRecordsPaths(records, expands, optFetchFunc, optFetchFunc == nil)
}

// ExpandRecordsConcurrently is the same as [App.ExpandRecords] but the
// independent expand paths may be fetched in parallel,
// aka. fetchFunc must be safe for concurrent use.
//
// The paths are always fetched one by one in a transaction.
func ExpandRecordsConcurrently(app App, records []*Record, expands []string, fetchFunc ExpandFetchFunc) map[string]error {
	ba := asBaseApp(app)
	if ba == nil {
		return app.ExpandRecords(records, expands, fetchFunc)
	}

	return ba.expandRecordsPaths(records, expands, fetchFunc, true)
}

// maxConcurrentExpands limits the db connections that a single expand call can use.
const maxConcurrentExpands = 4

func (app *BaseApp) expandRecordsPaths(records []*Record, expands []string, fetchFunc ExpandFetchFunc, concurrent bool) map[string]error {
	normalized := normalizeExpands(expands)

	failed := map[string]error{}

	// the queries of a transaction share a single connection
	if len(normalized) < 2 || !concurrent || app.IsTransactional() {
		for _, expand := range normalized {
			if err := app.expandRecords(records, expand, fetchFunc, 1); err != nil {
				failed[expand] = err
			}
		}
		return failed
	}

	fetched := make([]*fetchedExpand, len(normalized))
	errs := make([]error, len(normalized))

	group := new(errgroup.Group)
	group.SetLimit(maxConcurrentExpands)
	for i, expand := range normalized {
		group.Go(func() error {
			errs[i] = routine.SafeWrap(func() (err error) {
				fetched[i], err = app.fetchExpand(records, expand, fetchFunc, 1)
				return err
			})()
			return nil
		})
	}
	_ = group.Wait()

	// the records are changed only from here and always in the order of the paths
	for i, expand := range normalized {
		if errs[i] != nil {
			failed[expand] = errs[i]
			continue
		}
		fetched[i].apply(records)
	}

	return failed
}

// Deprecated
var indirectExpandRegexOld = regexp.MustCompile(`^(\w+)\((\w+)\)$`)

var indirectExpandRegex = regexp.MustCompile(`^(\w+)_via_(\w+)$`)

// expandRecords fetches and assigns the expandPath relations to the provided records.
func (app *BaseApp) expandRecords(records []*Record, expandPath string, fetchFunc ExpandFetchFunc, recursionLevel int) error {
	fetched, err := app.fetchExpand(records, expandPath, fetchFunc, recursionLevel)
	if err != nil {
		return err
	}

	fetched.apply(records)

	return nil
}

// fetchedExpand contains the loaded relations of a single expand path.
type fetchedExpand struct {
	relField *RelationField
	rels     []*Record

	// backRelIds are the back-related record ids grouped by the id of the
	// record they refer to (nil for direct relations)
	backRelIds map[string][]string
}

// relIds returns the ids of the relations of the provided record.
func (f *fetchedExpand) relIds(record *Record) []string {
	if ids, ok := f.backRelIds[record.Id]; ok {
		return ids
	}
	return record.GetStringSlice(f.relField.Name)
}

// notes:
// - if fetchFunc is nil, app.FindRecordsByIds will be used
// - all records are expected to be from the same collection
// - if maxNestedRels(6) is reached, the function returns nil ignoring the remaining expand path
// - the provided records are not modified (it is executed concurrently for the different paths)
func (app *BaseApp) fetchExpand(records []*Record, expandPath string, fetchFunc ExpandFetchFunc, recursionLevel int) (*fetchedExpand, error) {
	if fetchFunc == nil {
		// load a default fetchFunc
		fetchFunc = func(relField *RelationField, relIds []string) ([]*Record, error) {
			return app.FindRecordsByIds(relField.CollectionId, relIds)
		}
	}

	if expandPath == "" || recursionLevel > maxNestedRels || len(records) == 0 {
		return nil, nil
	}

	mainCollection := records[0].Collection()

	var relField *RelationField

	result := &fetchedExpand{}

	parts := strings.SplitN(expandPath, ".", 2)
	var matches []string

	// @todo remove the old syntax support
	if strings.Contains(parts[0], "(") {
		matches = indirectExpandRegexOld.FindStringSubmatch(parts[0])
		if len(matches) == 3 {
			app.Logger().Warn("Deprecated expand format", "current", matches[0], "recommended", matches[1]+"_via_"+matches[2])
		}
	} else {
		matches = indirectExpandRegex.FindStringSubmatch(parts[0])
	}

	if len(matches) == 3 {
		indirectRel, _ := getCollectionByModelOrIdentifier(app, matches[1])
		if indirectRel != nil && !app.CollectionVisible(indirectRel) {
			return nil, nil
		}
		if indirectRel == nil {
			return nil, fmt.Errorf("couldn't find back-related collection %q", matches[1])
		}

		indirectRelField, _ := indirectRel.Fields.GetByName(matches[2]).(*RelationField)
		if indirectRelField == nil || indirectRelField.CollectionId != mainCollection.Id {
			return nil, fmt.Errorf("couldn't find back-relation field %q in collection %q", matches[2], indirectRel.Name)
		}

		var err error
		result.backRelIds, err = app.findBackRelIds(indirectRel, indirectRelField, records)
		if err != nil {
			return nil, err
		}

		// indirect/back relation
		relField = &RelationField{
			Name:         parts[0],
			MaxSelect:    2147483647,
			CollectionId: indirectRel.Id,
			Hidden:       indirectRelField.Hidden,
		}
		if _, ok := dbutils.FindSingleColumnUniqueIndex(indirectRel.Indexes, indirectRelField.GetName()); ok {
			relField.MaxSelect = 1
		}
	} else {
		// direct relation
		relField, _ = mainCollection.Fields.GetByName(parts[0]).(*RelationField)
		if relField == nil {
			return nil, fmt.Errorf("couldn't find relation field %q in collection %q", parts[0], mainCollection.Name)
		}

		// resolve the related collection only to apply the instance visibility check
		// (the records fetch itself is delegated to fetchFunc)
		relCollection, _ := getCollectionByModelOrIdentifier(app, relField.CollectionId)
		if relCollection != nil && !app.CollectionVisible(relCollection) {
			return nil, nil
		}
		if relCollection == nil {
			return nil, fmt.Errorf("couldn't find related collection %q", relField.CollectionId)
		}
	}

	// ---------------------------------------------------------------

	result.relField = relField

	// extract the unique ids of the relations to expand
	// (the initial size assumes that most of the relations are single and unique)
	existsSet := make(map[string]struct{}, len(records))
	relIds := make([]string, 0, len(records))
	for _, record := range records {
		ids := result.relIds(record)
		for _, id := range ids {
			if _, ok := existsSet[id]; !ok {
				existsSet[id] = struct{}{}
				relIds = append(relIds, id)
			}
		}
	}
	existsSet = nil //nolint:ineffassign

	// fetch rels
	rels, relsErr := fetchFunc(relField, relIds)
	if relsErr != nil {
		return nil, relsErr
	}

	// expand nested fields
	if len(parts) > 1 {
		err := app.expandRecords(rels, parts[1], fetchFunc, recursionLevel+1)
		if err != nil {
			return nil, err
		}
	}

	result.rels = rels

	return result, nil
}

// apply assigns the loaded relations to the expand of the provided records.
func (f *fetchedExpand) apply(records []*Record) {
	if f == nil {
		return // nothing to expand
	}

	relField := f.relField

	// reindex with the rel id
	indexedRels := make(map[string]*Record, len(f.rels))
	for _, rel := range f.rels {
		indexedRels[rel.Id] = rel
	}

	for _, model := range records {
		// init expand if not already
		// (this is done to ensure that the "expand" key will be returned in the response even if empty)
		if model.expand == nil {
			model.SetExpand(nil)
		}

		// add the back-related id(s) as a dynamic relation field value to
		// allow accessing them in the same manner as the direct ones
		if ids := f.backRelIds[model.Id]; len(ids) > 0 {
			model.Set(relField.Name, ids)
		}

		relIds := f.relIds(model)

		validRels := make([]*Record, 0, len(relIds))
		for _, id := range relIds {
			if rel, ok := indexedRels[id]; ok {
				validRels = append(validRels, rel)
			}
		}

		if len(validRels) == 0 {
			continue // no valid relations
		}

		expandData := model.Expand()

		// normalize access to the previously expanded rel records (if any)
		var oldExpandedRels []*Record
		switch v := expandData[relField.Name].(type) {
		case nil:
			// no old expands
		case *Record:
			oldExpandedRels = []*Record{v}
		case []*Record:
			oldExpandedRels = v
		}

		// merge expands
		for _, oldExpandedRel := range oldExpandedRels {
			// find a matching rel record
			for _, rel := range validRels {
				if rel.Id != oldExpandedRel.Id {
					continue
				}

				rel.MergeExpand(oldExpandedRel.Expand())
			}
		}

		// update the expanded data
		if relField.IsMultiple() {
			expandData[relField.Name] = validRels
		} else {
			expandData[relField.Name] = validRels[0]
		}

		model.SetExpand(expandData)
	}
}

// maxBackRelsPerRecord is the max number of back-relations that will be expanded for a single record.
// (the limit is arbitrary chosen and may change in the future)
const maxBackRelsPerRecord = 1000

// findBackRelIds returns the ids of the backCollection records that refer to
// the provided records with their backField, grouped by the referred record id.
func (app *BaseApp) findBackRelIds(backCollection *Collection, backField *RelationField, records []*Record) (map[string][]string, error) {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.Id)
	}
	ids = list.ToUniqueStringSlice(ids)

	db := app.ConcurrentDB()
	table := db.QuoteSimpleTableName(backCollection.Name)
	column := "[[__br." + inflector.Columnify(backField.Name) + "]]"
	if backCollection.IsView() || backCollection.IsExternal() {
		column = "CAST(" + column + " AS TEXT)" // could be of any type
	}

	// the order in which the rows would be returned if queried separately for each record
	order := "[[__br.ctid]]"
	if backCollection.IsView() {
		order = "[[__br.id]]" // views don't have system columns
	}

	var query string
	if !backField.IsMultiple() && !backCollection.IsView() && hasLeadingIndex(backCollection, backField.Name) {
		// a separate index lookup for each record that stops when the limit is reached
		query = fmt.Sprintf(
			`SELECT [[__p.id]] AS [[parent]], [[__r.id]] AS [[id]]
			FROM unnest(CAST({:ids} AS TEXT[])) AS {{__p}}([[id]])
			CROSS JOIN LATERAL (SELECT [[__br.id]] FROM %s {{__br}} WHERE %s = [[__p.id]] LIMIT %d) {{__r}}`,
			table, column, maxBackRelsPerRecord,
		)
	} else {
		// a single table scan for all records
		from := table + " {{__br}}"
		parent := column
		if backField.IsMultiple() {
			from += fmt.Sprintf(
				" CROSS JOIN LATERAL (SELECT DISTINCT [[__je.value]] FROM %s {{__je}}) {{__v}}",
				fieldJSONEach(app, backCollection, backField, "__br."+inflector.Columnify(backField.Name)),
			)
			parent = "[[__v.value]]"
		}
		query = fmt.Sprintf(
			`SELECT [[parent]], [[id]] FROM (
				SELECT %s AS [[parent]], [[__br.id]] AS [[id]], ROW_NUMBER() OVER (PARTITION BY %s ORDER BY %s) AS [[num]]
				FROM %s
				WHERE %s = ANY(CAST({:ids} AS TEXT[]))
			) {{__r}} WHERE [[num]] <= %d ORDER BY [[parent]], [[num]]`,
			parent, parent, order, from, parent, maxBackRelsPerRecord,
		)
	}

	rows := []struct {
		Parent string `db:"parent"`
		Id     string `db:"id"`
	}{}
	err := db.NewQuery(query).Bind(dbx.Params{"ids": textArrayLiteral(ids)}).All(&rows)
	if err != nil {
		return nil, err
	}

	result := make(map[string][]string, len(ids))
	for _, row := range rows {
		result[row.Parent] = append(result[row.Parent], row.Id)
	}

	return result, nil
}

// hasLeadingIndex reports whether the collection has a
// regular index that starts with the specified column.
func hasLeadingIndex(collection *Collection, column string) bool {
	for _, raw := range collection.Indexes {
		index := dbutils.ParseIndex(raw)
		if index.Where == "" &&
			len(index.Columns) > 0 &&
			index.Columns[0].Collate == "" &&
			strings.EqualFold(index.Columns[0].Name, column) {
			return true
		}
	}

	return false
}

// normalizeExpands normalizes expand strings and merges self containing paths
// (eg. ["a.b.c", "a.b", "   test  ", "  ", "test"] -> ["a.b.c", "test"]).
func normalizeExpands(paths []string) []string {
	// normalize paths
	normalized := make([]string, 0, len(paths))
	for _, p := range paths {
		p = strings.ReplaceAll(p, " ", "") // replace spaces
		p = strings.Trim(p, ".")           // trim incomplete paths
		if p != "" {
			normalized = append(normalized, p)
		}
	}

	// merge containing paths
	result := make([]string, 0, len(normalized))
	for i, p1 := range normalized {
		var skip bool
		for j, p2 := range normalized {
			if i == j {
				continue
			}
			if strings.HasPrefix(p2, p1+".") {
				// skip because there is more detailed expand path
				skip = true
				break
			}
		}
		if !skip {
			result = append(result, p1)
		}
	}

	return list.ToUniqueStringSlice(result)
}
