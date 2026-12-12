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
