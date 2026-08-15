-- Tables for the interest_graph offline pipeline (theme-driven user
-- modeling, eBay RecSys'25 adaptation). Non-destructive: all names are
-- prefixed `interest_graph_*` so they cannot collide with existing
-- tables, and every statement is `IF NOT EXISTS`-guarded.
--
-- Owned by `pipeline/interest_graph/` (see that directory's README). The
-- tables are populated by:
--   run_student.py        → interest_graph_user_graph
--   decompose_paths.py    → interest_graph_paths
--   interest_to_recall.py → interest_graph_recall_cache

CREATE TABLE IF NOT EXISTS interest_graph_user_graph (
    anilist_user_id   BIGINT       PRIMARY KEY,
    sexpr             TEXT         NOT NULL,
    parsed            JSONB        NOT NULL,   -- normalized DAG: nodes, edges
    n_nodes           INTEGER      NOT NULL,
    n_edges           INTEGER      NOT NULL,
    teacher_model     TEXT         NOT NULL,   -- model id that produced this row
    generated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS interest_graph_user_graph_generated_at_idx
    ON interest_graph_user_graph (generated_at);


CREATE TABLE IF NOT EXISTS interest_graph_paths (
    id                BIGSERIAL    PRIMARY KEY,
    anilist_user_id   BIGINT       NOT NULL,
    path_text         TEXT         NOT NULL,   -- "Sci-fi → Mecha → 90s OVA"
    path_nodes        JSONB        NOT NULL,   -- ordered list of node names
    path_types        JSONB        NOT NULL,   -- aligned interest-type tags
    depth             SMALLINT     NOT NULL,
    sink_anime_ids    BIGINT[]     NOT NULL,   -- anime in user history that fall under this path
    cross_genre       BOOLEAN      NOT NULL DEFAULT FALSE,
    UNIQUE (anilist_user_id, path_text)
);

CREATE INDEX IF NOT EXISTS interest_graph_paths_user_idx
    ON interest_graph_paths (anilist_user_id);


CREATE TABLE IF NOT EXISTS interest_graph_recall_cache (
    id                BIGSERIAL    PRIMARY KEY,
    path_id           BIGINT       NOT NULL REFERENCES interest_graph_paths(id) ON DELETE CASCADE,
    query_expansion   TEXT         NOT NULL,
    candidate_anime   BIGINT[]     NOT NULL,
    generated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS interest_graph_recall_cache_path_idx
    ON interest_graph_recall_cache (path_id);
