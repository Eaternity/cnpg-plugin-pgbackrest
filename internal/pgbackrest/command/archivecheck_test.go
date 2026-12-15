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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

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
			Expect(segments).To(Equal(map[string]bool{
				"000000010000000000000005": true,
				"000000010000000000000006": true,
			}))
		})

		It("fails on output that is not JSON", func() {
			_, err := ArchivedSegmentsFromListing("P00 WARN: something")
			Expect(err).To(HaveOccurred())
		})
	})

	It("reports the missing segments in order", func() {
		Expect(MissingSegments(
			[]string{"A", "B", "C"},
			map[string]bool{"B": true},
		)).To(Equal([]string{"A", "C"}))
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
