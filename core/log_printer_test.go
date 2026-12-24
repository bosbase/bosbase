package core

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"testing"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/tools/list"
	"github.com/bosbase/bosbase-enterprise/tools/logger"
)

// useTestSchema points the default DB connection of this test to a new schema.
// (the helpers of the tests package can't be imported from the core package)
func useTestSchema(t *testing.T) {
	dsn := os.Getenv("SASSPB_POSTGRES_URL")
	if dsn == "" {
		dsn = os.Getenv("PB_TEST_POSTGRES_URL")
	}
	u, err := url.Parse(dsn)
	if dsn == "" || err != nil {
		t.Fatal("missing or invalid PB_TEST_POSTGRES_URL")
	}

	db, err := dbx.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("pbcore_%d", time.Now().UnixNano())
	if _, err := db.NewQuery("CREATE SCHEMA IF NOT EXISTS ext; CREATE EXTENSION IF NOT EXISTS vector WITH SCHEMA ext; CREATE SCHEMA " + schema).Execute(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.NewQuery("DROP SCHEMA " + schema + " CASCADE").Execute()
		_ = db.Close()
	})

	query := u.Query()
	query.Set("search_path", schema+",ext")
	u.RawQuery = query.Encode()
	t.Setenv("SASSPB_POSTGRES_URL", u.String())
}

func TestBaseAppLoggerLevelDevPrint(t *testing.T) {
	testLogLevel := 4

	scenarios := []struct {
		name            string
		isDev           bool
		levels          []int
		printedLevels   []int
		persistedLevels []int
	}{
		{
			"dev mode",
			true,
			[]int{testLogLevel - 1, testLogLevel, testLogLevel + 1},
			[]int{testLogLevel - 1, testLogLevel, testLogLevel + 1},
			[]int{testLogLevel, testLogLevel + 1},
		},
		{
			"nondev mode",
			false,
			[]int{testLogLevel - 1, testLogLevel, testLogLevel + 1},
			[]int{},
			[]int{testLogLevel, testLogLevel + 1},
		},
	}

	for _, s := range scenarios {
		t.Run(s.name, func(t *testing.T) {
			useTestSchema(t)
			testDataDir := t.TempDir()

			app := NewBaseApp(BaseAppConfig{
				DataDir: testDataDir,
				IsDev:   s.isDev,
			})
			defer app.ResetBootstrapState()

			if err := app.Bootstrap(); err != nil {
				t.Fatal(err)
			}

			// silence query logs
			app.concurrentDB.(*dbx.DB).ExecLogFunc = func(ctx context.Context, t time.Duration, sql string, result sql.Result, err error) {}
			app.concurrentDB.(*dbx.DB).QueryLogFunc = func(ctx context.Context, t time.Duration, sql string, rows *sql.Rows, err error) {}
			app.nonconcurrentDB.(*dbx.DB).ExecLogFunc = func(ctx context.Context, t time.Duration, sql string, result sql.Result, err error) {}
			app.nonconcurrentDB.(*dbx.DB).QueryLogFunc = func(ctx context.Context, t time.Duration, sql string, rows *sql.Rows, err error) {}

			app.Settings().Logs.MinLevel = testLogLevel
			if err := app.Save(app.Settings()); err != nil {
				t.Fatal(err)
			}

			var printedLevels []int
			var persistedLevels []int

			ctx := context.Background()

			// track printed logs
			originalPrintLog := printLog
			defer func() {
				printLog = originalPrintLog
			}()
			printLog = func(log *logger.Log) {
				printedLevels = append(printedLevels, int(log.Level))
			}

			// track persisted logs
			app.OnModelAfterCreateSuccess("_logs").BindFunc(func(e *ModelEvent) error {
				l, ok := e.Model.(*Log)
				if ok {
					persistedLevels = append(persistedLevels, l.Level)
				}
				return e.Next()
			})

			// write and persist logs
			for _, l := range s.levels {
				app.Logger().Log(ctx, slog.Level(l), "test")
			}
			handler, ok := app.Logger().Handler().(*logger.BatchHandler)
			if !ok {
				t.Fatalf("Expected BatchHandler, got %v", app.Logger().Handler())
			}
			if err := handler.WriteAll(ctx); err != nil {
				t.Fatalf("Failed to write all logs: %v", err)
			}

			// check persisted log levels
			if len(s.persistedLevels) != len(persistedLevels) {
				t.Fatalf("Expected persisted levels \n%v\ngot\n%v", s.persistedLevels, persistedLevels)
			}
			for _, l := range persistedLevels {
				if !list.ExistInSlice(l, s.persistedLevels) {
					t.Fatalf("Missing expected persisted level %v in %v", l, persistedLevels)
				}
			}

			// check printed log levels
			if len(s.printedLevels) != len(printedLevels) {
				t.Fatalf("Expected printed levels \n%v\ngot\n%v", s.printedLevels, printedLevels)
			}
			for _, l := range printedLevels {
				if !list.ExistInSlice(l, s.printedLevels) {
					t.Fatalf("Missing expected printed level %v in %v", l, printedLevels)
				}
			}
		})
	}
}
