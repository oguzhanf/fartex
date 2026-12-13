package ledger

import "testing"

func TestMigrationOrder(t *testing.T) {
	t.Run("embedded", func(t *testing.T) {
		migrations, err := embeddedMigrations()
		if err != nil {
			t.Fatal(err)
		}
		if len(migrations) == 0 || migrations[0].path != "migrations/0001_init.sql" {
			t.Fatalf("embedded migrations must begin with 0001_init.sql: %v", migrations)
		}
		for index, migration := range migrations {
			if migration.version != index+1 {
				t.Errorf("migration %q has version %d, want %d", migration.path, migration.version, index+1)
			}
		}
	})

	t.Run("sorts by prefix", func(t *testing.T) {
		migrations, err := orderMigrations([]string{
			"migrations/0003_alpha.sql",
			"migrations/0001_zulu.sql",
			"migrations/0002_bravo.sql",
		})
		if err != nil {
			t.Fatal(err)
		}
		for index, migration := range migrations {
			if migration.version != index+1 {
				t.Errorf("migration at index %d has version %d, want %d", index, migration.version, index+1)
			}
		}
	})

	t.Run("rejects duplicate versions", func(t *testing.T) {
		_, err := orderMigrations([]string{"migrations/0001_first.sql", "migrations/0001_repeat.sql"})
		if err == nil {
			t.Fatal("duplicate version accepted")
		}
	})

	t.Run("rejects gaps", func(t *testing.T) {
		_, err := orderMigrations([]string{"migrations/0001_first.sql", "migrations/0003_third.sql"})
		if err == nil {
			t.Fatal("version gap accepted")
		}
	})
}

// Every service waits for LatestSchemaVersion before it starts, so adding the
// migration of the model and the gateway heartbeat raises what each service needs
// to 13. A floor, not an exact number: a later migration raises it again.
func TestRequiredSchemaVersionIncludesTheModelAndHealthMigration(t *testing.T) {
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	if latest < 13 {
		t.Fatalf("the latest schema version is %d, want 13 or more", latest)
	}
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if got := migrations[12].path; got != "migrations/0013_model_of_run_and_gateway_health.sql" {
		t.Errorf("migration 13 is %q", got)
	}
}

// Migration 0014 holds the fixes of the review of 0013. It is a file of its own: 0013 was
// applied on a running stack and is never edited.
func TestRequiredSchemaVersionIncludesTheModelReviewMigration(t *testing.T) {
	latest, err := LatestSchemaVersion()
	if err != nil {
		t.Fatal(err)
	}
	if latest < 14 {
		t.Fatalf("the latest schema version is %d, want 14 or more", latest)
	}
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) < 14 {
		t.Fatalf("there are %d migrations, want 14 or more", len(migrations))
	}
	if got := migrations[13].path; got != "migrations/0014_model_review_fixes.sql" {
		t.Errorf("migration 14 is %q", got)
	}
}
