package repository

import (
	"context"
	"encoding/json"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/platform/graph"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

type ClipRepository struct{ store *graph.Store }

func NewClipRepository(s *graph.Store) *ClipRepository { return &ClipRepository{store: s} }

func (r *ClipRepository) query(ctx context.Context, tx domain.Tx, cypher string, args map[string]any) ([]*neo4j.Record, error) {
	native, err := r.store.Unwrap(tx)
	if err != nil {
		return nil, err
	}
	result, err := native.Run(ctx, cypher, args)
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	rows, err := result.Collect(ctx)
	if err != nil {
		return nil, domain.ErrUnavailable
	}
	return rows, nil
}

// Store.Within holds the OwnerState lock before every repository operation.
// The lock serializes the clip revision check with candidate and receipt writes.
func (r *ClipRepository) Clip(ctx context.Context, tx domain.Tx, project, id string) (domain.Clip, error) {
	rows, err := r.query(ctx, tx, `MATCH (c:Clip {id:$id,projectID:$project}) RETURN c.data,c.status`, map[string]any{"project": project, "id": id})
	var clip domain.Clip
	if err != nil {
		return clip, err
	}
	if len(rows) == 0 {
		return clip, domain.ErrIncomplete
	}
	if rows[0].Values[1] == "deleted" {
		return clip, domain.ErrDeleted
	}
	if err = decodeCapture(rows[0], 0, &clip); err != nil {
		return domain.Clip{}, err
	}
	return clip, nil
}

func (r *ClipRepository) SaveClip(ctx context.Context, tx domain.Tx, clip domain.Clip) error {
	data, err := json.Marshal(clip)
	if err != nil {
		return domain.ErrInvalidInput
	}
	rows, err := r.query(ctx, tx, `
WITH 1 AS gate
WHERE NOT EXISTS { MATCH (:TaskTombstone {projectID:$project,id:$task}) }
  AND NOT EXISTS { MATCH (:SourceTombstone {projectID:$project,digest:$digest}) }
  AND NOT EXISTS { MATCH (:Tombstone {id:$artifact}) }
MERGE (c:Clip {id:$id})
ON CREATE SET c.projectID=$project,c.taskID=$task
WITH c WHERE c.projectID=$project AND c.taskID=$task AND coalesce(c.status,'')<>'deleted'
SET c.data=$data,c.status=$status,c.artifactID=$artifact,c.digest=$digest,c.createdAt=$created
RETURN c.id`, map[string]any{"id": clip.ID, "project": clip.ProjectID, "task": clip.TaskID, "created": clip.CreatedAt.UnixNano(), "data": string(data), "status": clip.Status, "artifact": clip.ArtifactID, "digest": clip.Digest})
	if err != nil {
		return err
	}
	if len(rows) != 1 {
		return domain.ErrDeleted
	}
	return nil
}

func (r *ClipRepository) ListClips(ctx context.Context, tx domain.Tx, project, status string, afterAt int64, afterID string, limit int) ([]domain.Clip, error) {
	rows, err := r.query(ctx, tx, `
MATCH (c:Clip {projectID:$project}), (a:Artifact {id:c.artifactID,state:'ready'}), (p:CapturePolicy {projectID:$project})
WHERE c.status IN ['pending','ingested','failed'] AND ($status='' OR c.status=$status)
  AND (c.createdAt>$at OR (c.createdAt=$at AND c.id>$after))
  AND (p.revision IS NULL OR a.policyRevision=p.revision OR EXISTS {
    MATCH (:PolicyEligibility {artifactID:a.id,generation:a.generation,digest:a.digest,policyRevision:p.revision,eligible:true})
  })
  AND NOT EXISTS { MATCH (:Tombstone {id:a.id}) }
  AND NOT EXISTS { MATCH (:SourceTombstone {projectID:$project,digest:a.digest}) }
  AND NOT EXISTS { MATCH (:TaskTombstone {projectID:$project,id:c.taskID}) }
RETURN c.data ORDER BY c.createdAt,c.id LIMIT $limit`, map[string]any{"project": project, "status": status, "at": afterAt, "after": afterID, "limit": limit})
	if err != nil {
		return nil, err
	}
	clips := make([]domain.Clip, 0, len(rows))
	for _, row := range rows {
		var clip domain.Clip
		if err = decodeCapture(row, 0, &clip); err != nil {
			return nil, err
		}
		clips = append(clips, clip)
	}
	return clips, nil
}
