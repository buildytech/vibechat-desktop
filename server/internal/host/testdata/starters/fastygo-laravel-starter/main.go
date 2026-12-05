// Command site is the FastyGo starter: one binary with the site, the admin panel and SQLite.
//
//	site                      serve (migrates and seeds first; AUTO_MIGRATE=false skips it)
//	site dev                  serve on 127.0.0.1 with APP_ENV=local and APP_DEBUG=true
//	site --preset blog        any preset: corporate, blog, shop, crm, kanban
//	site admin:user EMAIL     create or change a panel account (password from a prompt or stdin)
//	site --version            print the starter version
//	site <command>            any Laravel command: migrate, db:seed, key:generate, route:list...
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/web"

	"app/bootstrap"
	"app/internal/boot"
	"app/internal/version"
)

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "version") {
		fmt.Println("site", version.Version)
		return 0
	}
	prepared, err := boot.Prepare(os.Args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	os.Args = append([]string{os.Args[0]}, prepared.Args...)

	app, err := laravel.New(bootstrap.Options())
	if err == nil {
		defer func() { _ = app.Close() }()
		if prepared.AutoMigrate {
			err = migrateAndSeed(app)
		}
		if err == nil {
			err = app.Run(context.Background())
		}
	}
	return exitCode(err)
}

// migrateAndSeed brings the database up to date and seeds the first admin and the preset's
// demo data (both seeders check for existing rows, so this is safe on every start).
func migrateAndSeed(app *laravel.App) error {
	ctx := context.Background()
	quiet := console.New(nil, os.Stderr, os.Stderr)
	if err := app.Call(ctx, quiet, "migrate", "--force"); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := app.Call(ctx, quiet, "db:seed", "--force"); err != nil {
		return fmt.Errorf("db:seed: %w", err)
	}
	return nil
}

// exitCode reports err the way laravel.Run does and returns the process exit code.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	code := 1
	if exit, ok := errors.AsType[*console.ExitError](err); ok {
		code, err = exit.Code, exit.Err
	}
	if err != nil {
		console.New(nil, os.Stdout, os.Stderr).Error(err.Error())
	}
	if panicked, ok := errors.AsType[*web.PanicError](err); ok {
		_, _ = os.Stderr.Write(panicked.Stack)
	}
	return code
}
