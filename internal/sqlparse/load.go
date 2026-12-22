package sqlparse

import (
	"context"
	"fmt"

	"migcheck/internal/gitplan"
)

// Load verifies the planned blob identity before reading and parsing its bytes.
func Load(ctx context.Context, source *gitplan.Snapshot, planned gitplan.Migration) (Migration, error) {
	if err := ctx.Err(); err != nil {
		return Migration{}, err
	}
	file, err := source.File(planned.Path)
	if err != nil {
		return Migration{}, err
	}
	if file.BlobOID != planned.BlobOID || file.Mode != planned.Mode {
		return Migration{}, fmt.Errorf("migration %q does not match the planned blob identity and mode", planned.Path)
	}
	data, err := source.ReadLimit(ctx, planned.Path, MaxFileBytes)
	if err != nil {
		return Migration{}, err
	}
	migration, err := Parse(planned.Path, data)
	if err != nil {
		return Migration{}, err
	}
	if err := ctx.Err(); err != nil {
		return Migration{}, err
	}
	migration.BlobOID = file.BlobOID
	return migration, nil
}
