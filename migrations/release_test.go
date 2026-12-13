package migrations_test

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/LUOSENGWA/MFGraph/migrations"
)

// These hashes come from module-v0.1.0, independent of the current checkout.
// Checks inside the migration runner cannot detect a changed file on a fresh DB.
func TestReleasedMigrations(t *testing.T) {
	sources := map[string]fs.FS{"mysql": migrations.MySQL(), "kernel": migrations.Kernel()}
	for path, want := range map[string]string{
		"kernel/0000_bootstrap.sql":               "4482c5e3dd8194b3fc547d5b53315f470765ce8b6c4da3caac54ccf3d41b0ac2",
		"kernel/0001_project_owner.sql":           "6406297a8b822bb1945c99be0b74fd673a1ff4f8ef73978398f24449846e1b7d",
		"mysql/0001_workspaces.sql":               "5db9975bf6a0a7e6456c6794a983036f7c8e3be24b34d1cd06c2a13a7cd8d714",
		"mysql/0002_workstreams_branches.sql":     "6be2823df26174fbc32f800364189117d2fcbadd7fe63ce9a38d0aaf14053f5d",
		"mysql/0003_snapshots.sql":                "dbfef320ae91b8da2d91464590c56acef95ce590861e1b5d01afe45100f39f1f",
		"mysql/0004_blobs.sql":                    "fca8b824fa5d8b1068c1df8c713b623609b5643aab128a7a126e04492d6a9bfc",
		"mysql/0006_uploads.sql":                  "722989f6d154cd6f3a9d48bd21998cd4d33201e848b303da416ef580b835afda",
		"mysql/0008_usage_outbox_idempotency.sql": "c672d2a46b043889880e4a915a2fe52598f675950348087d7e872549f6715e77",
		"mysql/0009_actor_types.sql":              "9a84e09820e0075f574a08e2b6a45ac25eb2662a03930d0c1cb1648e42287ddf",
	} {
		component, file, _ := strings.Cut(path, "/")
		b, err := fs.ReadFile(sources[component], file)
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != want {
			t.Errorf("%s changed since module-v0.1.0: got %s, want %s", path, got, want)
		}
	}
}
