package apis_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/compdani/pb-postgress/apis"
	"github.com/compdani/pb-postgress/core"
	"github.com/compdani/pb-postgress/tests"
	"github.com/compdani/pb-postgress/tools/filesystem"
	"github.com/compdani/pb-postgress/tools/inflector"
	"github.com/compdani/pb-postgress/tools/logger"
	"github.com/compdani/pb-postgress/tools/picker"
	"github.com/compdani/pb-postgress/tools/search"
	"golang.org/x/crypto/bcrypt"
)

// Baseline performance suite. The HTTP benchmarks need a disposable Postgres
// server (they are skipped without PB_TEST_DB_DSN), the last three don't:
//
//	PB_TEST_DB_DSN=... go test ./apis -run='^$' \
//	  -bench='^Benchmark(Record|Auth|File|Picker|Inflector)' -benchmem
//
// The expensive setup lives in the parent benchmark, which Go runs only once,
// and everything measured is a sub-benchmark, so that the b.N calibration
// (and -count) doesn't bootstrap a new app for each attempt.
//
// queries/op counts the statements issued through dbx, incl. those inside
// transactions. BEGIN/COMMIT and the driver's own prepare round trips are not
// seen by the dbx log hooks and are not part of it, while the background cache
// sync poll (every 2s) is, which is why it can be slightly above a whole number.

const (
	perfPosts      = 200
	perfUsers      = 20
	perfCategories = 8
	perfOrgs       = 2

	perfOrgRule    = `@request.auth.orgId = orgId`
	perfSignedRule = `@request.auth.id != ""`
)

// -------------------------------------------------------------------
// query counter
// -------------------------------------------------------------------

type perfQueryCounter struct {
	total      atomic.Int64
	logInserts atomic.Int64
}

// newPerfQueryCounter attaches a counter to the distinct db pools of the app
// (the aux builders usually are the very same instances as the main ones).
func newPerfQueryCounter(b *testing.B, app core.App) *perfQueryCounter {
	b.Helper()

	c := new(perfQueryCounter)

	seen := map[*dbx.DB]struct{}{}
	for _, builder := range []dbx.Builder{
		app.ConcurrentDB(),
		app.NonconcurrentDB(),
		app.AuxConcurrentDB(),
		app.AuxNonconcurrentDB(),
	} {
		db, ok := builder.(*dbx.DB)
		if !ok {
			b.Fatalf("expected *dbx.DB, got %T", builder)
		}
		if _, ok := seen[db]; ok {
			continue
		}
		seen[db] = struct{}{}

		db.QueryLogFunc = func(_ context.Context, _ time.Duration, _ string, _ *sql.Rows, _ error) {
			c.total.Add(1)
		}
		db.ExecLogFunc = func(_ context.Context, _ time.Duration, query string, res sql.Result, _ error) {
			c.total.Add(1)
			if res != nil && strings.HasPrefix(query, `INSERT INTO "_logs"`) {
				if n, err := res.RowsAffected(); err == nil && n > 0 {
					c.logInserts.Add(n)
				}
			}
		}
	}

	return c
}

// -------------------------------------------------------------------
// environment
// -------------------------------------------------------------------

type perfOptions struct {
	// userCost is the bcrypt cost of the perf_users password field
	// (default to the min one, so that the fixtures are cheap to create).
	userCost int

	// logsMaxDays enables the activity logs.
	logsMaxDays int

	// posts allows changing the perf_posts collection before its creation.
	posts func(c *core.Collection)
}

type perfEnv struct {
	app     *tests.TestApp
	mux     http.Handler
	queries *perfQueryCounter

	userToken      string // perf_users record from org0
	superuserToken string

	fileURL  string
	fileSize int

	// seq generates values that are unique for the lifetime of the app,
	// no matter how many times the sub-benchmarks are invoked
	seq atomic.Int64
}

func perfId(prefix string, i int) string {
	return fmt.Sprintf("%s%0*d", prefix, 15-len(prefix), i)
}

func perfOrg(i int) string {
	return fmt.Sprintf("org%d", i%perfOrgs)
}

func perfMust(b *testing.B, err error) {
	b.Helper()
	if err != nil {
		b.Fatal(err)
	}
}

// newPerfEnv bootstraps an app with the fixtures. It must be called from the
// parent benchmark; everything is torn down when the parent completes.
func newPerfEnv(b *testing.B, opts perfOptions) *perfEnv {
	b.Helper()

	goroutines := runtime.NumGoroutine()

	app, err := tests.NewTestApp(b)
	perfMust(b, err)
	b.Cleanup(func() {
		b.StopTimer()
		app.Cleanup()
		perfCheckGoroutines(b, goroutines)
	})

	env := &perfEnv{app: app}

	// persisted (and not only changed in memory) so that a settings reload
	// can't silently toggle the logs in the middle of a run
	app.Settings().Logs.MaxDays = opts.logsMaxDays
	app.Settings().RateLimits.Enabled = false
	perfMust(b, app.Save(app.Settings()))

	env.createFixtures(b, opts)

	user, err := app.FindRecordById("perf_users", perfId("user", 0))
	perfMust(b, err)
	env.userToken, err = user.NewAuthToken()
	perfMust(b, err)

	superuser, err := app.FindAuthRecordByEmail(core.CollectionNameSuperusers, "test@example.com")
	perfMust(b, err)
	env.superuserToken, err = superuser.NewAuthToken()
	perfMust(b, err)

	router, err := apis.NewRouter(app)
	perfMust(b, err)
	env.mux, err = router.BuildMux()
	perfMust(b, err)

	env.queries = newPerfQueryCounter(b, app)

	return env
}

func perfCheckGoroutines(b *testing.B, before int) {
	b.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			stack := make([]byte, 1<<20)
			stack = stack[:runtime.Stack(stack, true)]
			b.Errorf("leaked goroutines: %d before, %d after\n%s", before, runtime.NumGoroutine(), stack)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (env *perfEnv) createFixtures(b *testing.B, opts perfOptions) {
	b.Helper()

	app := env.app
	public := ""
	signed := perfSignedRule

	autodates := func(c *core.Collection) {
		c.Fields.Add(
			&core.AutodateField{Name: "created", OnCreate: true},
			&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
		)
	}

	users := core.NewAuthCollection("perf_users")
	users.ListRule, users.ViewRule, users.CreateRule = &public, &public, &public
	users.Fields.Add(&core.TextField{Name: "name"}, &core.TextField{Name: "orgId"})
	autodates(users)
	password := users.Fields.GetByName(core.FieldNamePassword).(*core.PasswordField)
	password.Cost = opts.userCost
	if password.Cost == 0 {
		password.Cost = bcrypt.MinCost
	}
	perfMust(b, app.Save(users))

	categories := core.NewBaseCollection("perf_categories")
	categories.ListRule, categories.ViewRule = &public, &public
	categories.Fields.Add(&core.TextField{Name: "name"})
	autodates(categories)
	perfMust(b, app.Save(categories))

	posts := core.NewBaseCollection("perf_posts")
	posts.ListRule, posts.ViewRule = &public, &signed
	posts.CreateRule, posts.UpdateRule = &signed, &signed
	posts.Fields.Add(
		&core.TextField{Name: "title", Required: true},
		&core.TextField{Name: "body"},
		&core.TextField{Name: "orgId"},
		&core.NumberField{Name: "score"},
		&core.BoolField{Name: "published"},
		&core.DateField{Name: "publishedAt"},
		&core.JSONField{Name: "meta"},
		&core.SelectField{Name: "tags", MaxSelect: 3, Values: []string{"news", "tech", "sport", "music", "travel"}},
		&core.RelationField{Name: "author", CollectionId: users.Id, MaxSelect: 1},
		&core.RelationField{Name: "category", CollectionId: categories.Id, MaxSelect: 1},
	)
	autodates(posts)
	if opts.posts != nil {
		opts.posts(posts)
	}
	perfMust(b, app.Save(posts))

	// note: no index on "post", same as what a user gets by default
	comments := core.NewBaseCollection("perf_comments")
	comments.ListRule, comments.ViewRule = &public, &public
	comments.Fields.Add(
		&core.TextField{Name: "message"},
		&core.RelationField{Name: "post", CollectionId: posts.Id, MaxSelect: 1},
		&core.RelationField{Name: "author", CollectionId: users.Id, MaxSelect: 1},
	)
	autodates(comments)
	perfMust(b, app.Save(comments))

	files := core.NewBaseCollection("perf_files")
	files.ListRule, files.ViewRule = &public, &public
	files.Fields.Add(&core.TextField{Name: "title"}, &core.FileField{Name: "file", MaxSelect: 1, MaxSize: 1 << 20})
	perfMust(b, app.Save(files))

	allTags := []string{"news", "tech", "sport", "music", "travel"}

	perfMust(b, app.RunInTransaction(func(txApp core.App) error {
		save := func(c *core.Collection, id string, data map[string]any) error {
			record := core.NewRecord(c)
			record.Load(data)
			record.Id = id
			return txApp.Save(record)
		}

		for i := range perfUsers {
			if err := save(users, perfId("user", i), map[string]any{
				"email":    fmt.Sprintf("user%d@example.com", i),
				"password": "1234567890",
				"verified": true,
				"name":     fmt.Sprintf("User %d", i),
				"orgId":    perfOrg(i),
			}); err != nil {
				return err
			}
		}

		for i := range perfCategories {
			if err := save(categories, perfId("category", i), map[string]any{
				"name": fmt.Sprintf("Category %d", i),
			}); err != nil {
				return err
			}
		}

		comment := 0
		for i := range perfPosts {
			if err := save(posts, perfId("post", i), map[string]any{
				"title":       fmt.Sprintf("Post %d", i),
				"body":        strings.Repeat("Lorem ipsum dolor sit amet. ", 10),
				"orgId":       perfOrg(i),
				"score":       i,
				"published":   i%3 != 0,
				"publishedAt": time.Date(2024, 1, 1, i, 0, 0, 0, time.UTC),
				"meta":        map[string]any{"score": i % 100, "lang": "en", "stats": map[string]any{"views": i * 10}},
				"tags":        []string{allTags[i%5], allTags[(i+1)%5]},
				"author":      perfId("user", i%perfUsers),
				"category":    perfId("category", i%perfCategories),
			}); err != nil {
				return err
			}

			for range 3 + i%3 {
				if err := save(comments, perfId("comment", comment), map[string]any{
					"message": fmt.Sprintf("Comment %d", comment),
					"post":    perfId("post", i),
					"author":  perfId("user", comment%perfUsers),
				}); err != nil {
					return err
				}
				comment++
			}
		}

		return nil
	}))

	content := []byte(strings.Repeat("0123456789abcdef", 1024)) // 16KB
	file, err := filesystem.NewFileFromBytes(content, "perf.txt")
	perfMust(b, err)
	fileRecord := core.NewRecord(files)
	fileRecord.Set("title", "perf")
	fileRecord.Set("file", file)
	perfMust(b, app.Save(fileRecord))
	env.fileURL = "/api/files/" + files.Id + "/" + fileRecord.Id + "/" + fileRecord.GetString("file")
	env.fileSize = len(content)

	// don't leave the query plans at the mercy of the autovacuum timing
	for _, c := range []*core.Collection{users, categories, posts, comments, files} {
		_, err := app.NonconcurrentDB().NewQuery("ANALYZE {{" + c.Name + "}}").Execute()
		perfMust(b, err)
	}
}

// -------------------------------------------------------------------
// request helpers
// -------------------------------------------------------------------

type perfRequest struct {
	method string
	url    string
	token  string
	body   string
}

func (env *perfEnv) do(r perfRequest) (*httptest.ResponseRecorder, error) {
	req := httptest.NewRequest(r.method, r.url, strings.NewReader(r.body))
	if r.body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.token != "" {
		req.Header.Set("Authorization", r.token)
	}

	rec := httptest.NewRecorder()
	env.mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent {
		return rec, fmt.Errorf("%s %s: unexpected status %d: %s", r.method, r.url, rec.Code, rec.Body.String())
	}

	return rec, nil
}

// list performs an unmeasured list request and returns its items, so that
// the benchmarks can verify that they measure what they claim to.
func (env *perfEnv) list(b *testing.B, r perfRequest, expectedItems int) []map[string]any {
	b.Helper()

	rec, err := env.do(r)
	perfMust(b, err)

	var result struct {
		Items []map[string]any `json:"items"`
	}
	perfMust(b, json.Unmarshal(rec.Body.Bytes(), &result))
	if len(result.Items) != expectedItems {
		b.Fatalf("%s: expected %d items, got %d", r.url, expectedItems, len(result.Items))
	}

	return result.Items
}

func (env *perfEnv) start(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	env.queries.total.Store(0)
	env.queries.logInserts.Store(0)
}

func (env *perfEnv) stop(b *testing.B) {
	b.StopTimer()
	b.ReportMetric(float64(env.queries.total.Load())/float64(b.N), "queries/op")
}

func (env *perfEnv) runSequential(b *testing.B, next func() perfRequest) {
	env.start(b)
	for range b.N {
		if _, err := env.do(next()); err != nil {
			b.Fatal(err)
		}
	}
	env.stop(b)
}

// parallel executes b.N requests from GOMAXPROCS goroutines.
func (env *perfEnv) parallel(b *testing.B, next func() perfRequest) {
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := env.do(next()); err != nil {
				b.Error(err) // Fatal is not allowed outside of the benchmark goroutine
				return
			}
		}
	})
}

func (env *perfEnv) runParallel(b *testing.B, next func() perfRequest) {
	env.start(b)
	env.parallel(b, next)
	env.stop(b)
}

func perfSame(r perfRequest) func() perfRequest {
	return func() perfRequest { return r }
}

func (env *perfEnv) nextCreate(token string) func() perfRequest {
	return func() perfRequest {
		n := int(env.seq.Add(1))
		return perfRequest{
			method: http.MethodPost,
			url:    "/api/collections/perf_posts/records",
			token:  token,
			body: fmt.Sprintf(
				`{"title":"New post %d","body":"Lorem ipsum","orgId":"org0","score":%d,"published":true,"publishedAt":"2024-01-01 10:00:00.000Z","meta":{"score":%d},"tags":["news","tech"],"author":%q,"category":%q}`,
				n, n, n%100, perfId("user", n%perfUsers), perfId("category", n%perfCategories),
			),
		}
	}
}

// nextUpdate cycles only through the org0 posts because
// the others are not updatable by the regular user.
func (env *perfEnv) nextUpdate(token string) func() perfRequest {
	return func() perfRequest {
		n := int(env.seq.Add(1))
		return perfRequest{
			method: http.MethodPatch,
			url:    "/api/collections/perf_posts/records/" + perfId("post", (n*perfOrgs)%perfPosts),
			token:  token,
			body:   fmt.Sprintf(`{"title":"Updated post %d","score":%d}`, n, n),
		}
	}
}

func perfListURL(query string) string {
	return "/api/collections/perf_posts/records?perPage=30" + query
}

// -------------------------------------------------------------------
// HTTP benchmarks
// -------------------------------------------------------------------

func BenchmarkRecordsList(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	for _, s := range []struct{ name, query string }{
		{"WithTotal", ""},
		{"SkipTotal", "&skipTotal=1"},
	} {
		r := perfRequest{method: http.MethodGet, url: perfListURL(s.query)}
		env.list(b, r, 30)
		b.Run(s.name, func(b *testing.B) { env.runSequential(b, perfSame(r)) })
	}
}

func BenchmarkRecordsListWithAuthRule(b *testing.B) {
	env := newPerfEnv(b, perfOptions{posts: func(c *core.Collection) {
		rule := perfOrgRule
		c.ListRule = &rule
	}})

	r := perfRequest{method: http.MethodGet, url: perfListURL(""), token: env.userToken}
	for _, item := range env.list(b, r, 30) {
		if item["orgId"] != "org0" {
			b.Fatalf("the list rule was not applied: %v", item)
		}
	}
	b.Run("OrgRule", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

func BenchmarkRecordsListWithDirectExpand(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	r := perfRequest{method: http.MethodGet, url: perfListURL("&expand=author,category")}
	for _, item := range env.list(b, r, 30) {
		expand, _ := item["expand"].(map[string]any)
		if expand["author"] == nil || expand["category"] == nil {
			b.Fatalf("missing expand: %v", item)
		}
	}
	b.Run("AuthorCategory", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

func BenchmarkRecordsListWithBackRelExpand(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	r := perfRequest{method: http.MethodGet, url: perfListURL("&expand=perf_comments_via_post")}
	for _, item := range env.list(b, r, 30) {
		expand, _ := item["expand"].(map[string]any)
		if comments, _ := expand["perf_comments_via_post"].([]any); len(comments) < 3 {
			b.Fatalf("missing expand: %v", item)
		}
	}
	b.Run("CommentsViaPost", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

func BenchmarkRecordsListWithJSONAndMultiFilter(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	// note: `:each` is needed because without it a multi-select column is
	// compared as a whole, and "tags ?= 'news'" fails with 400 on Postgres
	// ("invalid input syntax for type json")
	filter := `tags:each ?= 'news' && meta.score > 50`

	r := perfRequest{method: http.MethodGet, url: perfListURL("&filter=" + url.QueryEscape(filter))}
	for _, item := range env.list(b, r, 30) {
		tags, _ := item["tags"].([]any)
		meta, _ := item["meta"].(map[string]any)
		if score, _ := meta["score"].(float64); !slices.Contains(tags, any("news")) || score <= 50 {
			b.Fatalf("the filter was not applied: %v", item)
		}
	}
	b.Run("TagsAndMetaScore", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

func BenchmarkRecordsListWithFieldsPicker(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	r := perfRequest{method: http.MethodGet, url: perfListURL("&fields=id,title,score,tags")}
	for _, item := range env.list(b, r, 30) {
		if len(item) != 4 {
			b.Fatalf("expected only the 4 picked fields, got %v", item)
		}
	}
	b.Run("FourFields", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

func BenchmarkRecordViewAuth(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	b.Run("SignedInRule", func(b *testing.B) {
		env.runSequential(b, func() perfRequest {
			return perfRequest{
				method: http.MethodGet,
				url:    "/api/collections/perf_posts/records/" + perfId("post", int(env.seq.Add(1))%perfPosts),
				token:  env.userToken,
			}
		})
	})
}

// Creates as a regular user, i.e. including the create rule check.
func BenchmarkRecordCreate(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	b.Run("Sequential", func(b *testing.B) { env.runSequential(b, env.nextCreate(env.userToken)) })
	b.Run("Parallel", func(b *testing.B) { env.runParallel(b, env.nextCreate(env.userToken)) })
}

func perfOrgUpdateRule(c *core.Collection) {
	rule := perfOrgRule
	c.UpdateRule = &rule
}

func BenchmarkRecordUpdate(b *testing.B) {
	env := newPerfEnv(b, perfOptions{posts: perfOrgUpdateRule})

	b.Run("SuperuserSequential", func(b *testing.B) { env.runSequential(b, env.nextUpdate(env.superuserToken)) })
	b.Run("RuleCheckedSequential", func(b *testing.B) { env.runSequential(b, env.nextUpdate(env.userToken)) })
	b.Run("Parallel", func(b *testing.B) { env.runParallel(b, env.nextUpdate(env.userToken)) })
}

// Same requests as RecordUpdate/Parallel and RecordCreate/Parallel (which are
// the no-logs reference), but with an activity log written for each of them.
//
// The logger writes in batches of 200 or after 3s of inactivity. The timed
// section ends once all logs are stored, otherwise the result would depend on
// how many batches happened to be flushed before the last request.
func BenchmarkRecordUpdateWithActivityLogs(b *testing.B) {
	env := newPerfEnv(b, perfOptions{logsMaxDays: 5, posts: perfOrgUpdateRule})

	// the logs are written in bulk only if there are no custom model hooks,
	// so remove the TestApp ones to measure the same path as a regular app
	env.app.OnModelCreate().Unbind(tests.ModelEventCallsHookId)
	env.app.OnModelCreateExecute().Unbind(tests.ModelEventCallsHookId)
	env.app.OnModelAfterCreateSuccess().Unbind(tests.ModelEventCallsHookId)
	env.app.OnModelAfterCreateError().Unbind(tests.ModelEventCallsHookId)
	env.app.OnModelValidate().Unbind(tests.ModelEventCallsHookId)

	handler, ok := env.app.Logger().Handler().(*logger.BatchHandler)
	if !ok {
		b.Fatalf("expected *logger.BatchHandler, got %T", env.app.Logger().Handler())
	}
	blockCtx := context.WithValue(context.Background(), logger.BlockKey, true)

	run := func(b *testing.B, next func() perfRequest) {
		env.start(b)
		env.parallel(b, next)
		if b.Failed() {
			return
		}

		// The logs are queued and, once there are 200 of them, written from
		// goroutines, so keep flushing the remainder until all are stored.
		deadline := time.Now().Add(30 * time.Second)
		for env.queries.logInserts.Load() < int64(b.N) {
			if time.Now().After(deadline) {
				b.Fatalf("expected %d logs, got %d", b.N, env.queries.logInserts.Load())
			}
			perfMust(b, handler.WriteAll(blockCtx))
			time.Sleep(100 * time.Microsecond)
		}
		env.stop(b)
	}

	b.Run("ParallelPatch", func(b *testing.B) { run(b, env.nextUpdate(env.userToken)) })
	b.Run("ParallelPost", func(b *testing.B) { run(b, env.nextCreate(env.userToken)) })
}

// Guest sign-up with the default bcrypt cost.
func BenchmarkAuthUserCreate(b *testing.B) {
	env := newPerfEnv(b, perfOptions{userCost: bcrypt.DefaultCost})

	b.Run("Cost10", func(b *testing.B) {
		env.runSequential(b, func() perfRequest {
			return perfRequest{
				method: http.MethodPost,
				url:    "/api/collections/perf_users/records",
				body: fmt.Sprintf(
					`{"email":"new%d@example.com","password":"1234567890","passwordConfirm":"1234567890","name":"New","orgId":"org0"}`,
					env.seq.Add(1),
				),
			}
		})
	})
}

func BenchmarkFileDownload(b *testing.B) {
	env := newPerfEnv(b, perfOptions{})

	r := perfRequest{method: http.MethodGet, url: env.fileURL}
	rec, err := env.do(r)
	perfMust(b, err)
	if rec.Body.Len() != env.fileSize {
		b.Fatalf("expected %d bytes, got %d", env.fileSize, rec.Body.Len())
	}
	b.Run("16KB", func(b *testing.B) { env.runSequential(b, perfSame(r)) })
}

// -------------------------------------------------------------------
// micro-benchmarks (no database)
// -------------------------------------------------------------------

// newPerfRecords returns in-memory records with exactly 20 fields (incl. the id).
func newPerfRecords(b *testing.B, total int) []*core.Record {
	b.Helper()

	c := core.NewBaseCollection("perf_micro")
	for i := range 6 {
		c.Fields.Add(&core.TextField{Name: fmt.Sprintf("text%d", i)})
	}
	for i := range 4 {
		c.Fields.Add(&core.NumberField{Name: fmt.Sprintf("number%d", i)})
	}
	c.Fields.Add(
		&core.TextField{Name: "title"},
		&core.NumberField{Name: "score"},
		&core.BoolField{Name: "active"},
		&core.DateField{Name: "date"},
		&core.JSONField{Name: "meta"},
		&core.SelectField{Name: "tags", MaxSelect: 3, Values: []string{"news", "tech", "sport"}},
		&core.RelationField{Name: "author", MaxSelect: 1},
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.AutodateField{Name: "updated", OnCreate: true, OnUpdate: true},
	)
	if len(c.Fields) != 20 {
		b.Fatalf("expected 20 fields, got %d", len(c.Fields))
	}

	records := make([]*core.Record, total)
	for i := range records {
		r := core.NewRecord(c)
		r.Id = perfId("micro", i)
		for j := range 6 {
			r.Set(fmt.Sprintf("text%d", j), "Lorem ipsum dolor sit amet")
		}
		for j := range 4 {
			r.Set(fmt.Sprintf("number%d", j), i*j)
		}
		r.Set("title", fmt.Sprintf("Title %d", i))
		r.Set("score", i)
		r.Set("active", true)
		r.Set("date", "2024-01-01 10:00:00.000Z")
		r.Set("meta", map[string]any{"score": i, "lang": "en"})
		r.Set("tags", []string{"news", "tech"})
		r.Set("author", perfId("user", i))
		r.SetRaw("created", r.GetDateTime("date"))
		r.SetRaw("updated", r.GetDateTime("date"))
		records[i] = r
	}

	return records
}

func BenchmarkRecordPublicExport(b *testing.B) {
	record := newPerfRecords(b, 1)[0]

	var export map[string]any
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		export = record.PublicExport()
	}
	b.StopTimer()

	if export["title"] != "Title 0" {
		b.Fatalf("unexpected export: %v", export)
	}
}

func BenchmarkPickerPick(b *testing.B) {
	result := &search.Result{
		Items:      newPerfRecords(b, 30),
		Page:       1,
		PerPage:    30,
		TotalItems: 30,
		TotalPages: 1,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := picker.Pick(result, "id,title,score"); err != nil {
			b.Fatal(err)
		}
	}
}

var perfSinkString string

func BenchmarkInflectorColumnify(b *testing.B) {
	for _, s := range []struct{ name, value string }{
		{"Clean", "perf_posts.publishedAt"},
		{"Dirty", "perf posts.(published)`At`"},
	} {
		b.Run(s.name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				perfSinkString = inflector.Columnify(s.value)
			}
		})
	}
}
