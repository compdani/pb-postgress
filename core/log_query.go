package core

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/tools/types"
)

// LogInstanceScope restricts logs to the current instance. Unattributed
// historical logs are excluded. Identity lookup failures never broaden access.
func LogInstanceScope(app App) dbx.Expression {
	base := AsBaseApp(app)
	if base == nil {
		return dbx.NewExp("1=0")
	}
	id, err := base.InstanceID()
	if err != nil || id == "" {
		return dbx.NewExp("1=0")
	}
	return dbx.HashExp{"instanceId": id}
}

// LogQuery returns a new Log select query scoped to the current instance.
func (app *BaseApp) LogQuery() *dbx.SelectQuery {
	return app.AuxModelQuery(&Log{}).AndWhere(LogInstanceScope(app))
}

// FindLogById finds a single Log entry by its id.
func (app *BaseApp) FindLogById(id string) (*Log, error) {
	model := &Log{}

	err := app.LogQuery().
		AndWhere(dbx.HashExp{"id": id}).
		Limit(1).
		One(model)

	if err != nil {
		return nil, err
	}

	return model, nil
}

// CountLogs returns the total number of log entries
// (optionally filtered by the provided non-nil expressions).
func (app *BaseApp) CountLogs(optExprs ...dbx.Expression) (int64, error) {
	var total int64

	q := app.LogQuery().Select("count(*)")

	for _, expr := range optExprs {
		if expr != nil { // add only the non-nil expressions
			q.AndWhere(expr)
		}
	}

	err := q.Row(&total)

	return total, err
}

// LogsStatsItem defines the total number of logs for a specific time period.
type LogsStatsItem struct {
	Date  types.DateTime `db:"date" json:"date"`
	Total int            `db:"total" json:"total"`
}

// LogsStats returns hourly grouped logs statistics.
func (app *BaseApp) LogsStats(expr dbx.Expression) ([]*LogsStatsItem, error) {
	result := []*LogsStatsItem{}

	hour := "substring(created, 1, 13) || ':00:00Z'"
	query := app.LogQuery().
		Select("count(id) as total", hour+" as date").
		GroupBy("date")

	if expr != nil {
		query.AndWhere(expr)
	}

	err := query.All(&result)

	return result, err
}

// DeleteOldLogs delete all logs that are created before createdBefore.
//
// For better performance the logs delete is executed as plain SQL statement,
// aka. no delete model hook events will be fired.
func (app *BaseApp) DeleteOldLogs(createdBefore time.Time) error {
	formattedDate := createdBefore.UTC().Format(types.DefaultDateLayout)
	expr := dbx.And(LogInstanceScope(app), dbx.NewExp("[[created]] <= {:date}", dbx.Params{"date": formattedDate}))

	_, err := app.auxNonconcurrentDB.Delete((&Log{}).TableName(), expr).Execute()

	return err
}

// SystemHookIdRealtimeRecordCreate is the id of the realtime OnModelAfterCreateSuccess
// handler that broadcasts the created records.
const SystemHookIdRealtimeRecordCreate = "__pbRealtimeRecordCreate__"

// ids of the builtin model hooks that do nothing for non-collection
// and non-record models, aka. it is safe to not trigger them for the logs
var logIgnoredHookIds = []string{
	systemHookIdCollection,
	systemHookIdCollectionGuard,
	systemHookIdCollectionScopeJoin,
	systemHookIdRecord,
	SystemHookIdRealtimeRecordCreate,
}

// hasLogCreateHooks reports whether there are custom hooks
// that have to be triggered for each created Log model.
func (app *BaseApp) hasLogCreateHooks() bool {
	tags := []string{LogsTableName}

	return app.OnModelCreate().HasHandlersFor(tags, logIgnoredHookIds...) ||
		app.OnModelValidate().HasHandlersFor(tags, logIgnoredHookIds...) ||
		app.OnModelCreateExecute().HasHandlersFor(tags, logIgnoredHookIds...) ||
		app.OnModelAfterCreateSuccess().HasHandlersFor(tags, logIgnoredHookIds...) ||
		app.OnModelAfterCreateError().HasHandlersFor(tags, logIgnoredHookIds...)
}

// logInsertColumns must match the [Log.DBExport] keys.
var logInsertColumns = []string{"id", "level", "message", "data", "created", "instanceId"}

// logInsertChunk limits the number of logs per INSERT
// (PostgreSQL allows max 65535 parameters per statement).
const logInsertChunk = 200

// insertLogs persists the logs with multi-row INSERT statements,
// aka. no create model hook events will be fired.
func insertLogs(app App, logs []*Log) error {
	db := app.AuxNonconcurrentDB()

	columns := make([]string, len(logInsertColumns))
	for i, c := range logInsertColumns {
		columns[i] = db.QuoteSimpleColumnName(c)
	}
	prefix := fmt.Sprintf("INSERT INTO %s (%s) VALUES ", db.QuoteSimpleTableName(LogsTableName), strings.Join(columns, ", "))

	for chunk := range slices.Chunk(logs, logInsertChunk) {
		params := make(dbx.Params, len(chunk)*len(logInsertColumns))

		var query strings.Builder
		query.WriteString(prefix)

		for i, model := range chunk {
			data, err := model.DBExport(app)
			if err != nil {
				return err
			}

			if i > 0 {
				query.WriteString(", ")
			}
			for j, c := range logInsertColumns {
				param := fmt.Sprintf("p%d_%d", i, j)
				params[param] = data[c]

				if j == 0 {
					query.WriteString("(")
				} else {
					query.WriteString(", ")
				}
				query.WriteString("{:" + param + "}")
			}
			query.WriteString(")")
		}

		if _, err := db.NewQuery(query.String()).Bind(params).Execute(); err != nil {
			return err
		}
	}

	return nil
}
