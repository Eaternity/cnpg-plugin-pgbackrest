/*
Copyright The CloudNativePG Contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package command

import (
	"context"
	"os"
	"path/filepath"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("GetBackupByAnnotatedName", func() {
	// answer puts a "pgbackrest" on PATH that prints the given answer to "pgbackrest info".
	answer := func(infoOutput string) {
		binDir := GinkgoT().TempDir()
		script := "#!/bin/sh\ncat <<'EOF'\n" + infoOutput + "\nEOF\n"
		Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte(script), 0o755)).To(Succeed()) //nolint:gosec
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	get := func() error {
		_, err := GetBackupByAnnotatedName(context.Background(), "backup-20261127120000", "eos-pg",
			&pgbackrestApi.PgbackrestConfiguration{}, os.Environ())
		return err
	}

	It("returns an error when no backup carries the name", func() {
		answer(`[{"archive":[],"backup":[],"cipher":"none","db":[],"name":"eos-pg",` +
			`"repo":[{"cipher":"none","key":1,"status":{"code":2,"message":"no valid backups"}}],` +
			`"status":{"code":2,"message":"no valid backups"}}]`)
		Expect(get()).To(MatchError(
			"no backup with annotation cnpg-backup-name=backup-20261127120000 in stanza eos-pg"))
	})

	It("names a repository that could not be read as the cause", func() {
		// what "pgbackrest info" prints for a repository read with the wrong cipher key
		answer("[{\"archive\":[],\"backup\":[],\"cipher\":\"aes-256-cbc\",\"db\":[],\"name\":\"eos-pg\"," +
			"\"repo\":[{\"cipher\":\"aes-256-cbc\",\"key\":1,\"status\":{\"code\":99," +
			"\"message\":\"[FormatError] unable to load info file: \x15\x06`b\x03o\"}}]," +
			"\"status\":{\"code\":99,\"message\":\"other\"}}]")
		err := get()
		Expect(err).To(MatchError(ContainSubstring("pgbackrest cannot read repository 1 of stanza eos-pg (status 99)")))
		Expect(err).To(MatchError(ContainSubstring("no backup with annotation cnpg-backup-name=backup-20261127120000")))
	})
})
