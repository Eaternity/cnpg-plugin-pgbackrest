/*
Copyright 2026, Holger Finger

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
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

// fakeRepoLs stands in for "pgbackrest repo-ls". Call number N answers with the file N of
// its directory, or with the file "default". An answer that starts with FAIL fails with the
// rest of it on stderr, one that starts with HANG does not return.
const fakeRepoLs = `#!/bin/sh
dir=%s
n=$(($(cat "$dir/calls" 2>/dev/null || echo 0) + 1))
echo "$n" > "$dir/calls"
echo "$@" >> "$dir/args"
answer="$dir/$n"
[ -f "$answer" ] || answer="$dir/default"
case "$(head -c 4 "$answer")" in
FAIL)
	tail -c +6 "$answer" >&2
	exit 49
	;;
HANG) exec sleep 30 ;;
esac
cat "$answer"
`

var _ = Describe("archive check", func() {
	Describe("WALSegmentsBetween", func() {
		It("returns a single segment", func() {
			Expect(WALSegmentsBetween("000000010000000000000006", "000000010000000000000006")).
				To(Equal([]string{"000000010000000000000006"}))
		})

		It("crosses a log ID boundary", func() {
			Expect(WALSegmentsBetween("0000000200000003000000FE", "000000020000000400000001")).To(Equal([]string{
				"0000000200000003000000FE",
				"0000000200000003000000FF",
				"000000020000000400000000",
				"000000020000000400000001",
			}))
		})

		It("rejects a range over two timelines", func() {
			_, err := WALSegmentsBetween("000000010000000000000006", "000000020000000000000007")
			Expect(err).To(HaveOccurred())
		})

		It("rejects a reversed range", func() {
			_, err := WALSegmentsBetween("000000010000000000000007", "000000010000000000000006")
			Expect(err).To(HaveOccurred())
		})

		It("rejects names that are not WAL segments", func() {
			_, err := WALSegmentsBetween("00000002.history", "000000020000000000000007")
			Expect(err).To(HaveOccurred())
		})
	})

	Describe("ArchivedSegmentsFromListing", func() {
		It("extracts the segment names of the archived files", func() {
			listing := `{
"000000010000000000000005-2b3c1d0e9f8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c.zst":{"type":"file","size":10,"time":1},
"000000010000000000000006-8f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6.zst":{"type":"file","size":10,"time":1},
"000000010000000000000006.00000028.backup":{"type":"file","size":10,"time":1},
".":{"type":"path"}}`
			segments, err := ArchivedSegmentsFromListing(listing)
			Expect(err).ToNot(HaveOccurred())
			Expect(segments).To(Equal(map[string]int{
				"000000010000000000000005": 1,
				"000000010000000000000006": 1,
			}))
		})

		It("counts the files of a segment that was archived twice", func() {
			listing := `{
"000000010000000000000006-2b3c1d0e9f8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c.zst":{"type":"file","size":10,"time":1},
"000000010000000000000006-8f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6.zst":{"type":"file","size":10,"time":1}}`
			segments, err := ArchivedSegmentsFromListing(listing)
			Expect(err).ToNot(HaveOccurred())
			Expect(segments).To(Equal(map[string]int{"000000010000000000000006": 2}))
		})

		It("fails on output that is not JSON", func() {
			_, err := ArchivedSegmentsFromListing("P00 WARN: something")
			Expect(err).To(HaveOccurred())
		})
	})

	It("reports the missing segments in order", func() {
		Expect(MissingSegments(
			[]string{"A", "B", "C"},
			map[string]int{"B": 1},
		)).To(Equal([]string{"A", "C"}))
	})

	It("reports the segments that are there more than once in order", func() {
		Expect(DuplicateSegments(
			[]string{"A", "B", "C", "D"},
			map[string]int{"A": 2, "B": 1, "D": 3, "E": 2},
		)).To(Equal([]string{"A", "D"}))
	})

	Describe("WaitForBackupWAL", func() {
		const (
			segment5 = `"000000010000000000000005-2b3c1d0e9f8a7b6c5d4e3f2a1b0c9d8e7f6a5b4c.zst":{"type":"file"}`
			segment6 = `"000000010000000000000006-8f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6.zst":{"type":"file"}`
			other6   = `"000000010000000000000006-0000000000000000000000000000000000000000.zst":{"type":"file"}`
		)

		var answers string

		// answer sets what call number n of the fake prints ("default": every other call).
		answer := func(n string, output string) {
			Expect(os.WriteFile(filepath.Join(answers, n), []byte(output), 0o600)).To(Succeed())
		}
		calls := func() string {
			content, err := os.ReadFile(filepath.Join(answers, "calls")) //nolint:gosec
			Expect(err).ToNot(HaveOccurred())
			return strings.TrimSpace(string(content))
		}

		// wait checks a backup that needs the segments 5 and 6.
		wait := func(ctx context.Context, timeout time.Duration) error {
			backupCatalog := &catalog.Catalog{Archive: []catalog.PgbackrestWALArchive{
				{ID: "18-1", Database: catalog.PgbackrestBackupDatabase{ID: 1, RepoKey: 1}},
			}}
			backup := &catalog.PgbackrestBackup{
				ID:       "20261127-120000F",
				Database: catalog.PgbackrestBackupDatabase{ID: 1, RepoKey: 1},
				WAL: catalog.PgbackrestBackupWALArchive{
					Start: "000000010000000000000005",
					Stop:  "000000010000000000000006",
				},
			}
			return WaitForBackupWAL(ctx, &pgbackrestApi.PgbackrestConfiguration{}, "eos-pg", os.Environ(),
				backupCatalog, backup, timeout, 20*time.Millisecond)
		}

		BeforeEach(func() {
			answers = GinkgoT().TempDir()
			binDir := GinkgoT().TempDir()
			script := fmt.Sprintf(fakeRepoLs, answers)
			Expect(os.WriteFile(filepath.Join(binDir, "pgbackrest"), []byte(script), 0o755)).To(Succeed()) //nolint:gosec
			GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		})

		It("lists the archive directory of the backup in its repository", func(ctx SpecContext) {
			answer("default", "{"+segment5+","+segment6+"}")
			Expect(wait(ctx, time.Minute)).To(Succeed())
			Expect(calls()).To(Equal("1"))

			args, err := os.ReadFile(filepath.Join(answers, "args")) //nolint:gosec
			Expect(err).ToNot(HaveOccurred())
			Expect(string(args)).To(HavePrefix("repo-ls --output=json --repo 1 "))
			Expect(strings.TrimSpace(string(args))).To(HaveSuffix(" archive/eos-pg/18-1/0000000100000000"))
		})

		It("waits for a segment that arrives later", func(ctx SpecContext) {
			answer("1", "{"+segment5+"}")
			answer("default", "{"+segment5+","+segment6+"}")
			Expect(wait(ctx, time.Minute)).To(Succeed())
			Expect(calls()).To(Equal("2"))
		})

		It("goes on after a listing that failed", func(ctx SpecContext) {
			answer("1", "FAIL\nERROR: [049]: unable to connect")
			answer("default", "{"+segment5+","+segment6+"}")
			Expect(wait(ctx, time.Minute)).To(Succeed())
			Expect(calls()).To(Equal("2"))
		})

		It("fails when a segment is still missing after the timeout", func(ctx SpecContext) {
			answer("default", "{"+segment5+"}")
			err := wait(ctx, time.Second)
			Expect(err).To(MatchError(ContainSubstring(
				"1 of 2 WAL segments between 000000010000000000000005 and 000000010000000000000006 " +
					"are not in repository 1 after 1s, first missing 000000010000000000000006")))
		})

		It("says so when the archive could not be listed until the timeout", func(ctx SpecContext) {
			answer("default", "FAIL\nERROR: [049]: unable to connect to the repository")
			err := wait(ctx, time.Second)
			Expect(err).To(MatchError(ContainSubstring("the WAL archive could not be listed")))
			Expect(err).To(MatchError(ContainSubstring("ERROR: [049]: unable to connect to the repository")))
			Expect(err).ToNot(MatchError(ContainSubstring("are not in repository")))
		})

		It("stops a listing that does not return at the timeout", func(ctx SpecContext) {
			answer("default", "HANG")
			started := time.Now()
			err := wait(ctx, time.Second)
			Expect(time.Since(started)).To(BeNumerically("<", 10*time.Second))
			Expect(err).To(MatchError(ContainSubstring("the WAL archive could not be listed")))
			Expect(err).To(MatchError(ContainSubstring("stopped before it finished")))
		})

		It("fails at once for a segment that is there twice", func(ctx SpecContext) {
			answer("default", "{"+segment5+","+segment6+","+other6+"}")
			err := wait(ctx, time.Minute)
			Expect(err).To(MatchError(ContainSubstring("more than once, first duplicate 000000010000000000000006")))
			Expect(calls()).To(Equal("1"))
		})

		It("returns when its context is cancelled", func(ctx SpecContext) {
			answer("default", "{"+segment5+"}")
			cancelled, cancel := context.WithCancel(ctx)
			time.AfterFunc(100*time.Millisecond, cancel)
			started := time.Now()
			Expect(wait(cancelled, time.Minute)).To(MatchError(context.Canceled))
			Expect(time.Since(started)).To(BeNumerically("<", 10*time.Second))
		})
	})

	Describe("ArchiveIDForBackup", func() {
		backupCatalog := &catalog.Catalog{Archive: []catalog.PgbackrestWALArchive{
			{ID: "18-1", Database: catalog.PgbackrestBackupDatabase{ID: 1, RepoKey: 1}},
			{ID: "18-1", Database: catalog.PgbackrestBackupDatabase{ID: 1, RepoKey: 2}},
			{ID: "18-2", Database: catalog.PgbackrestBackupDatabase{ID: 2, RepoKey: 2}},
		}}

		It("finds the archive of the backup's database and repository", func() {
			Expect(ArchiveIDForBackup(backupCatalog, &catalog.PgbackrestBackup{
				Database: catalog.PgbackrestBackupDatabase{ID: 2, RepoKey: 2},
			})).To(Equal("18-2"))
		})

		It("fails when there is no such archive", func() {
			_, err := ArchiveIDForBackup(backupCatalog, &catalog.PgbackrestBackup{
				Database: catalog.PgbackrestBackupDatabase{ID: 2, RepoKey: 1},
			})
			Expect(err).To(HaveOccurred())
		})
	})

	It("reads the repository key of a backup from pgbackrest info", func() {
		parsed, err := catalog.NewCatalogFromPgbackrestInfo(`[{"archive":[{"database":{"id":1,"repo-key":2},
"id":"18-1","max":"000000010000000000000007","min":"000000010000000000000001"}],
"backup":[{"archive":{"start":"000000010000000000000006","stop":"000000010000000000000006"},
"database":{"id":1,"repo-key":2},"label":"20261127-120000F","lsn":{"start":"0/6000028","stop":"0/6000158"},
"timestamp":{"start":1,"stop":2},"type":"full"}],
"cipher":"aes-256-cbc","db":[{"id":1,"repo-key":2,"system-id":1,"version":"18"}],"name":"eos-pg",
"repo":[{"cipher":"aes-256-cbc","key":2,"status":{"code":0,"message":"ok"}}],"status":{"code":0,"message":"ok"}}]`)
		Expect(err).ToNot(HaveOccurred())
		Expect(parsed.Backups[0].Database.RepoKey).To(Equal(2))
		Expect(ArchiveIDForBackup(parsed, &parsed.Backups[0])).To(Equal("18-1"))
	})
})
