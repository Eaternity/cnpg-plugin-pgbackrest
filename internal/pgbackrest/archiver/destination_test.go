/*
Copyright The CloudNativePG Contributors
Copyright 2025, Opera Norway AS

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

package archiver

import (
	"context"
	"os"
	"path/filepath"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CheckWalArchiveDestination", func() {
	// answer puts a "pgbackrest" on PATH that prints the given answer to "pgbackrest info".
	answer := func(infoOutput string) {
		binDir := GinkgoT().TempDir()
		script := "#!/bin/sh\ncat <<'EOF'\n" + infoOutput + "\nEOF\n"
		Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte(script), 0o755)).To(Succeed()) //nolint:gosec
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	check := func() error {
		return (&WALArchiver{}).CheckWalArchiveDestination(
			context.Background(), &pgbackrestApi.PgbackrestConfiguration{}, "eos-pg", os.Environ())
	}

	It("passes for a stanza that can be read", func() {
		answer(`[{"archive":[],"backup":[],"cipher":"none","db":[],"name":"eos-pg",` +
			`"repo":[{"cipher":"none","key":1,"status":{"code":2,"message":"no valid backups"}}],` +
			`"status":{"code":2,"message":"no valid backups"}}]`)
		Expect(check()).To(Succeed())
	})

	It("reports a stanza that has not been created", func() {
		answer(`[{"archive":[],"backup":[],"cipher":"none","db":[],"name":"eos-pg",` +
			`"repo":[{"cipher":"none","key":1,"status":{"code":1,"message":"missing stanza path"}}],` +
			`"status":{"code":1,"message":"missing stanza path"}}]`)
		Expect(check()).To(MatchError(ErrStanzaMissing))
	})

	It("fails when no repository can be read", func() {
		// what "pgbackrest info" prints for a repository read with the wrong cipher key
		answer("[{\"archive\":[],\"backup\":[],\"cipher\":\"aes-256-cbc\",\"db\":[],\"name\":\"eos-pg\"," +
			"\"repo\":[{\"cipher\":\"aes-256-cbc\",\"key\":1,\"status\":{\"code\":99," +
			"\"message\":\"[FormatError] unable to load info file: \x15\x06`b\x03o\"}}]," +
			"\"status\":{\"code\":99,\"message\":\"other\"}}]")
		err := check()
		Expect(err).To(MatchError(ContainSubstring("repository 1 of stanza eos-pg (status 99)")))
		Expect(err).To(MatchError(ContainSubstring("unable to load info file")))
	})

	It("passes while one of two repositories can still be read", func() {
		answer(`[{"archive":[],"backup":[],"cipher":"none","db":[],"name":"eos-pg",` +
			`"repo":[{"cipher":"none","key":1,"status":{"code":0,"message":"ok"}},` +
			`{"cipher":"none","key":2,"status":{"code":99,"message":"other"}}],` +
			`"status":{"code":4,"message":"different across repos"}}]`)
		Expect(check()).To(Succeed())
	})
})
