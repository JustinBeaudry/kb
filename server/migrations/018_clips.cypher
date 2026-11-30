CREATE CONSTRAINT clip_id IF NOT EXISTS FOR (clip:Clip) REQUIRE clip.id IS UNIQUE;
CREATE INDEX clip_inbox IF NOT EXISTS FOR (clip:Clip) ON (clip.projectID, clip.status, clip.createdAt, clip.id);
