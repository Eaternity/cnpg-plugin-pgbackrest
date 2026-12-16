/*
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

package restore

import (
	"context"
	"os"
	"path/filepath"

	cnpgv1 "github.com/cloudnative-pg/cloudnative-pg/api/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	doneBackup = `{"archive":{"start":"000000010000000000000006","stop":"000000010000000000000006"},` +
		`"database":{"id":1,"repo-key":1},"error":false,"label":"20250331-142029F",` +
		`"lsn":{"start":"0/6000028","stop":"0/6000158"},"timestamp":{"start":1743430829,"stop":1743430841},` +
		`"type":"full"}`

	okInfo = `[{"archive":[],"backup":[` + doneBackup + `],"cipher":"none","db":[],"name":"eos-pg",` +
		`"repo":[{"cipher":"none","key":1,"status":{"code":0,"message":"ok"}}],` +
		`"status":{"code":0,"message":"ok"}}]`

	missingStanzaInfo = `[{"archive":[],"backup":[],"cipher":"none","db":[],"name":"eos-pg",` +
		`"repo":[{"cipher":"none","key":1,"status":{"code":1,"message":"missing stanza path"}}],` +
		`"status":{"code":1,"message":"missing stanza path"}}]`

	// what "pgbackrest info" prints for a repository read with the wrong cipher key
	wrongKeyInfo = "[{\"archive\":[],\"backup\":[],\"cipher\":\"aes-256-cbc\",\"db\":[],\"name\":\"eos-pg\"," +
		"\"repo\":[{\"cipher\":\"aes-256-cbc\",\"key\":1,\"status\":{\"code\":99," +
		"\"message\":\"[FormatError] unable to load info file: \x15\x06`b\x03o\"}}]," +
		"\"status\":{\"code\":99,\"message\":\"other\"}}]"
)

var _ = Describe("loadBackupObjectFromExternalCluster", func() {
	// answer puts a "pgbackrest" on PATH that prints the given answer to "pgbackrest info".
	answer := func(infoOutput string) {
		binDir := GinkgoT().TempDir()
		script := "#!/bin/sh\ncat <<'EOF'\n" + infoOutput + "\nEOF\n"
		Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte(script), 0o755)).To(Succeed()) //nolint:gosec
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}

	// load asks for the latest backup, or for the one with the given ID. The archive has no
	// repository, so no credentials are read and no client is needed.
	load := func(backupID string) (*cnpgv1.Backup, error) {
		cluster := &cnpgv1.Cluster{
			ObjectMeta: metav1.ObjectMeta{Name: "restored", Namespace: "default"},
			Spec: cnpgv1.ClusterSpec{Bootstrap: &cnpgv1.BootstrapConfiguration{
				Recovery: &cnpgv1.BootstrapRecovery{},
			}},
		}
		if backupID != "" {
			cluster.Spec.Bootstrap.Recovery.RecoveryTarget = &cnpgv1.RecoveryTarget{BackupID: backupID}
		}
		backup, _, err := loadBackupObjectFromExternalCluster(
			context.Background(), nil, cluster, &pgbackrestApi.PgbackrestConfiguration{}, "eos-pg")
		return backup, err
	}

	It("returns the latest backup of a readable stanza", func() {
		answer(okInfo)
		backup, err := load("")
		Expect(err).ToNot(HaveOccurred())
		Expect(backup.Status.BackupID).To(Equal("20250331-142029F"))
	})

	It("names an unreadable repository when no backup is found", func() {
		answer(wrongKeyInfo)
		_, err := load("")
		Expect(err).To(MatchError(ContainSubstring("no target backup found")))
		Expect(err).To(MatchError(ContainSubstring("repository 1 of stanza eos-pg (status 99)")))
		Expect(err).To(MatchError(ContainSubstring("unable to load info file")))
	})

	It("names an unreadable repository when the requested backup is not found", func() {
		answer(wrongKeyInfo)
		_, err := load("20250331-142029F")
		Expect(err).To(MatchError(ContainSubstring("repository 1 of stanza eos-pg (status 99)")))
		Expect(err).To(MatchError(ContainSubstring("no backup found with ID 20250331-142029F")))
	})

	It("names a missing stanza when no backup is found", func() {
		answer(missingStanzaInfo)
		_, err := load("")
		Expect(err).To(MatchError("no target backup found in stanza eos-pg (status 1: missing stanza path)"))
	})

	It("names a missing stanza when the requested backup is not found", func() {
		answer(missingStanzaInfo)
		_, err := load("20250331-142029F")
		Expect(err).To(MatchError(
			"no backup found with ID 20250331-142029F in stanza eos-pg (status 1: missing stanza path)"))
	})

	It("leaves the error alone when the stanza is fine and the backup ID is not in it", func() {
		answer(okInfo)
		_, err := load("20990101-000000F")
		Expect(err).To(MatchError("no backup found with ID 20990101-000000F"))
	})
})
