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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"time"

	"github.com/cloudnative-pg/machinery/pkg/log"

	pgbackrestApi "github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/api"
	"github.com/operasoftware/cnpg-plugin-pgbackrest/internal/pgbackrest/catalog"
)

// The plugin runs "pgbackrest backup" with --no-archive-check, because
// pgBackRest's archive check insists on an archive_command that contains
// "pgbackrest", while CloudNativePG's archive_command is the instance manager.
// pgBackRest also calls pg_backup_stop() without waiting for archiving. Without
// a check of our own a backup could be reported as completed although the WAL
// needed to make it consistent never reached the repository.

// walSegmentsPerLogID is the number of WAL segments in one log ID (the middle
// eight hex digits of a segment name) for the default segment size of 16 MiB.
const walSegmentsPerLogID = 0x100

// WALSegmentsBetween returns the names of all WAL segments from start to stop,
// both included. Both must be on the same timeline. The default segment size
// of 16 MiB is assumed.
func WALSegmentsBetween(start, stop string) ([]string, error) {
	startTLI, startLog, startSeg, err := parseWALSegmentName(start)
	if err != nil {
		return nil, err
	}
	stopTLI, stopLog, stopSeg, err := parseWALSegmentName(stop)
	if err != nil {
		return nil, err
	}
	if startTLI != stopTLI {
		return nil, fmt.Errorf("backup WAL range %s..%s spans timelines", start, stop)
	}
	if stopSeg >= walSegmentsPerLogID || startSeg >= walSegmentsPerLogID {
		return nil, fmt.Errorf("WAL segment %s or %s does not fit a segment size of 16 MiB", start, stop)
	}

	first := startLog*walSegmentsPerLogID + startSeg
	last := stopLog*walSegmentsPerLogID + stopSeg
	if last < first {
		return nil, fmt.Errorf("backup WAL range %s..%s is reversed", start, stop)
	}

	segments := make([]string, 0, last-first+1)
	for n := first; n <= last; n++ {
		segments = append(segments, fmt.Sprintf("%08X%08X%08X", startTLI, n/walSegmentsPerLogID, n%walSegmentsPerLogID))
	}
	return segments, nil
}

func parseWALSegmentName(name string) (tli, logID, seg uint64, err error) {
	if len(name) != 24 {
		return 0, 0, 0, fmt.Errorf("invalid WAL segment name %q", name)
	}
	if tli, err = strconv.ParseUint(name[0:8], 16, 32); err != nil {
		return 0, 0, 0, fmt.Errorf("invalid WAL segment name %q: %w", name, err)
	}
	if logID, err = strconv.ParseUint(name[8:16], 16, 32); err != nil {
		return 0, 0, 0, fmt.Errorf("invalid WAL segment name %q: %w", name, err)
	}
	if seg, err = strconv.ParseUint(name[16:24], 16, 32); err != nil {
		return 0, 0, 0, fmt.Errorf("invalid WAL segment name %q: %w", name, err)
	}
	return tli, logID, seg, nil
}

// ArchivedSegmentsFromListing returns the WAL segment names found in the JSON
// output of "pgbackrest repo-ls --output=json" of an archive directory. The
// files there are named <segment>-<sha1>[.<compression extension>].
func ArchivedSegmentsFromListing(rawJSON string) (map[string]bool, error) {
	var listing map[string]struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &listing); err != nil {
		return nil, fmt.Errorf("cannot parse repo-ls output: %w", err)
	}

	segments := make(map[string]bool, len(listing))
	for name, entry := range listing {
		if entry.Type != "file" || len(name) < 25 || name[24] != '-' {
			continue
		}
		segments[name[:24]] = true
	}
	return segments, nil
}

// MissingSegments returns the segments of wanted that are not in archived,
// in order.
func MissingSegments(wanted []string, archived map[string]bool) []string {
	var missing []string
	for _, segment := range wanted {
		if !archived[segment] {
			missing = append(missing, segment)
		}
	}
	return missing
}

// ArchiveIDForBackup finds the archive ID (e.g. "18-1") that holds the WAL of
// a backup, in the repository that received the backup.
func ArchiveIDForBackup(backupCatalog *catalog.Catalog, backup *catalog.PgbackrestBackup) (string, error) {
	for _, archive := range backupCatalog.Archive {
		if archive.Database.ID == backup.Database.ID && archive.Database.RepoKey == backup.Database.RepoKey {
			return archive.ID, nil
		}
	}
	return "", fmt.Errorf(
		"no WAL archive for database id %d in repository %d",
		backup.Database.ID, backup.Database.RepoKey)
}

// listArchiveDirectory lists one directory of the WAL archive of a repository.
func listArchiveDirectory(
	ctx context.Context,
	configuration *pgbackrestApi.PgbackrestConfiguration,
	env []string,
	repoKey int,
	path string,
) (string, error) {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest")

	//nolint:prealloc
	options := []string{"repo-ls", "--output=json", "--repo", strconv.Itoa(repoKey)}
	options, err := AppendCloudProviderOptionsFromConfiguration(ctx, options, configuration)
	if err != nil {
		return "", err
	}
	options, err = AppendLogOptionsFromConfiguration(ctx, options, configuration)
	if err != nil {
		return "", err
	}
	options = append(options, path)

	var stdoutBuffer bytes.Buffer
	var stderrBuffer bytes.Buffer
	cmd := exec.CommandContext(ctx, "pgbackrest", options...) // #nosec G204
	cmd.Env = env
	cmd.Stdout = &stdoutBuffer
	cmd.Stderr = &stderrBuffer
	if err := cmd.Run(); err != nil {
		contextLogger.Error(err,
			"Can't list WAL archive directory",
			"options", options,
			"stderr", stderrBuffer.String())
		return "", err
	}
	return stdoutBuffer.String(), nil
}

// WaitForBackupWAL waits until every WAL segment from the start to the stop of
// the backup is in the WAL archive of the repository that received the backup.
// It returns an error if that does not happen within timeout.
func WaitForBackupWAL(
	ctx context.Context,
	configuration *pgbackrestApi.PgbackrestConfiguration,
	stanza string,
	env []string,
	backupCatalog *catalog.Catalog,
	backup *catalog.PgbackrestBackup,
	timeout time.Duration,
	interval time.Duration,
) error {
	contextLogger := log.FromContext(ctx).WithName("pgbackrest")

	archiveID, err := ArchiveIDForBackup(backupCatalog, backup)
	if err != nil {
		return err
	}
	wanted, err := WALSegmentsBetween(backup.WAL.Start, backup.WAL.Stop)
	if err != nil {
		return err
	}

	deadline := time.Now().Add(timeout)
	archived := make(map[string]bool, len(wanted))
	for {
		missing := MissingSegments(wanted, archived)
		if len(missing) == 0 {
			contextLogger.Info("All WAL segments of the backup are archived",
				"backup", backup.ID, "repo", backup.Database.RepoKey,
				"start", backup.WAL.Start, "stop", backup.WAL.Stop, "segments", len(wanted))
			return nil
		}

		// List each archive directory (one per log ID) that still has missing segments.
		directories := map[string]bool{}
		for _, segment := range missing {
			directories[segment[:16]] = true
		}
		names := make([]string, 0, len(directories))
		for directory := range directories {
			names = append(names, directory)
		}
		sort.Strings(names)
		for _, directory := range names {
			rawJSON, err := listArchiveDirectory(ctx, configuration, env, backup.Database.RepoKey,
				fmt.Sprintf("archive/%s/%s/%s", stanza, archiveID, directory))
			if err != nil {
				// A failed listing is retried until the deadline, like a missing segment.
				continue
			}
			found, err := ArchivedSegmentsFromListing(rawJSON)
			if err != nil {
				return err
			}
			for segment := range found {
				archived[segment] = true
			}
		}

		missing = MissingSegments(wanted, archived)
		if len(missing) == 0 {
			continue
		}
		if time.Now().After(deadline) {
			return fmt.Errorf(
				"backup %s: %d of %d WAL segments between %s and %s are not in repository %d after %s, first missing %s",
				backup.ID, len(missing), len(wanted), backup.WAL.Start, backup.WAL.Stop,
				backup.Database.RepoKey, timeout, missing[0])
		}
		contextLogger.Info("Waiting for the WAL of the backup to be archived",
			"backup", backup.ID, "missing", len(missing), "firstMissing", missing[0])

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
