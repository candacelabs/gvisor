-- name: PublishVersion :one
WITH RECURSIVE draft AS (
    SELECT w.repository, w.worker, sqlc.arg(ref_name)::text AS ref_name, w.base_commit AS parent,
           (w.memory_end - w.memory_start) / 4096 AS expected_pages
    FROM hive_workers w
    WHERE w.repository = sqlc.arg(repository) AND w.worker = sqlc.arg(worker)
      AND w.base_commit = sqlc.arg(parent) AND hive_valid_ref(sqlc.arg(ref_name))
), entries AS (
    SELECT staged.parent, string_to_array(staged.parent || '/' || staged.name, '/') AS parts,
           staged.kind, staged.content, octet_length(staged.content) AS size,
           hive_object_id('blob', staged.content)::text AS hash
    FROM draft
    JOIN hive_working_entries AS staged
      ON staged.repository = draft.repository AND staged.worker = draft.worker
), totals AS (
    SELECT count(*) FILTER (WHERE parent = 'memory') AS pages,
           count(*) AS files, COALESCE(sum(size), 0) AS bytes
    FROM entries
), directory_parts AS (
    (
        SELECT ARRAY['files']::text[] AS parts
        UNION ALL
        SELECT ARRAY['memory']::text[]
        UNION ALL
        SELECT parts[1:cardinality(parts) - 1] FROM entries
    )
    UNION
    SELECT parts[1:cardinality(parts) - 1]
    FROM directory_parts
    WHERE cardinality(parts) > 0
), paths AS (
    SELECT array_to_string(parts, '/') AS path,
           array_to_string(parts[1:cardinality(parts) - 1], '/') AS parent,
           parts[cardinality(parts)] AS name, cardinality(parts) AS depth, kind, blob, size
    FROM (
        SELECT parts, kind, hash AS blob, size::bigint FROM entries
        UNION ALL
        SELECT parts, 'dir'::text, NULL::text, NULL::bigint FROM directory_parts
    ) AS nodes
), tree_levels AS (
    -- Each step builds one depth using the hashes of its child directories.
    SELECT max(depth) + 1 AS depth, ARRAY[]::text[] AS paths,
           ARRAY[]::text[] AS hashes, ARRAY[]::bytea[] AS contents
    FROM paths WHERE kind = 'dir'
    UNION ALL
    SELECT previous.depth - 1, level.paths, level.hashes, level.contents
    FROM tree_levels AS previous
    CROSS JOIN LATERAL (
        SELECT array_agg(path ORDER BY convert_to(path, 'UTF8')) AS paths,
               array_agg(hive_object_id('tree', content) ORDER BY convert_to(path, 'UTF8')) AS hashes,
               array_agg(content ORDER BY convert_to(path, 'UTF8')) AS contents
        FROM (
            SELECT directory.path, COALESCE(string_agg(
                convert_to(CASE child.kind WHEN 'dir' THEN '40000' WHEN 'regular' THEN '100644'
                                           WHEN 'executable' THEN '100755' WHEN 'symlink' THEN '120000'
                           END || ' ' || child.name, 'UTF8') ||
                decode('00', 'hex') || decode(COALESCE(child.blob, subtree.hash), 'hex'),
                -- Git compares directory names with a trailing slash.
                ''::bytea ORDER BY convert_to(child.name || CASE WHEN child.kind = 'dir' THEN '/' ELSE '' END, 'UTF8')
            ), ''::bytea) AS content
            FROM paths AS directory
            LEFT JOIN paths AS child ON child.parent = directory.path AND child.depth = previous.depth
            LEFT JOIN ROWS FROM (unnest(previous.paths), unnest(previous.hashes)) AS subtree(path, hash)
              ON subtree.path = child.path AND child.kind = 'dir'
            WHERE directory.kind = 'dir' AND directory.depth = previous.depth - 1
            GROUP BY directory.path
        ) AS directory_contents
    ) AS level
    WHERE previous.depth > 0
), trees AS (
    SELECT tree.path, tree.hash, tree.content
    FROM tree_levels
    CROSS JOIN LATERAL ROWS FROM (unnest(tree_levels.paths), unnest(tree_levels.hashes), unnest(tree_levels.contents))
      AS tree(path, hash, content)
), root_tree AS (
    SELECT hash FROM trees WHERE path = ''
), commit_content AS (
    SELECT draft.repository, draft.ref_name, draft.parent,
           convert_to('tree ' || root_tree.hash || E'\n' ||
                      CASE WHEN draft.parent = '' THEN '' ELSE 'parent ' || draft.parent || E'\n' END ||
                      E'author Hive <hive@localhost> 0 +0000\ncommitter Hive <hive@localhost> 0 +0000\n\nHive version\n',
                      'UTF8') AS content
    FROM draft CROSS JOIN root_tree CROSS JOIN totals
    WHERE totals.pages = draft.expected_pages
      AND NOT EXISTS (
          SELECT 1 FROM paths GROUP BY path
          HAVING count(*) > 1 OR bool_or(kind = 'symlink' AND size = 0)
      )
      AND NOT EXISTS (
          SELECT parent, name FROM csf_hive_tree_paths
          WHERE repository = draft.repository AND tree = root_tree.hash
          EXCEPT SELECT parent, name FROM paths WHERE depth > 0
      )
), version AS (
    SELECT repository, ref_name, parent, content, hive_object_id('commit', content)::text AS hash
    FROM commit_content
), created_ref AS (
    INSERT INTO csf_hive_refs (repository, name, target, symbolic)
    SELECT repository, ref_name, hash, '' FROM version WHERE parent = ''
      AND hive_ref_available(repository, ref_name)
    ON CONFLICT (repository, name) DO NOTHING
    RETURNING repository, target
), advanced_ref AS (
    UPDATE csf_hive_refs AS refs
    SET target = version.hash
    FROM version
    WHERE version.parent <> '' AND refs.symbolic = '' AND refs.target = version.parent
      AND refs.repository = version.repository AND refs.name = version.ref_name
      AND EXISTS (
          SELECT 1 FROM hive_versions AS parent_version
          WHERE parent_version.repository = version.repository AND parent_version.revision = version.parent
      )
    RETURNING refs.repository, refs.target
), changed_ref AS (
    SELECT repository, target FROM created_ref
    UNION ALL
    SELECT repository, target FROM advanced_ref
), objects AS (
    SELECT hash, 'blob'::text AS type, content FROM entries
    UNION
    SELECT hash, 'tree'::text, content FROM trees
    UNION
    SELECT hash, 'commit'::text, content FROM version
), stored_objects AS (
    INSERT INTO csf_hive_objects AS stored (repository, hash, type, size, content)
    SELECT changed_ref.repository, objects.hash, objects.type, octet_length(objects.content), objects.content
    FROM changed_ref CROSS JOIN objects
    ORDER BY objects.hash
    -- A mismatch violates the NOT NULL constraint and rolls back the publication.
    ON CONFLICT (repository, hash) DO UPDATE SET content = NULL
    WHERE (stored.type, stored.size, stored.content) IS DISTINCT FROM
          (excluded.type, excluded.size, excluded.content)
), added_index AS (
    INSERT INTO csf_hive_tree_indexes AS stored (repository, tree, files, bytes)
    SELECT changed_ref.repository, root_tree.hash, totals.files, totals.bytes
    FROM changed_ref CROSS JOIN root_tree CROSS JOIN totals
    ON CONFLICT (repository, tree) DO UPDATE SET files = CASE
        WHEN (stored.files, stored.bytes) = (excluded.files, excluded.bytes) THEN stored.files
    END
    RETURNING repository, tree
), stored_paths AS (
    -- Lock the index before its paths, in the same order as Hive. Repair
    -- missing paths and abort if an existing path disagrees with the tree.
    INSERT INTO csf_hive_tree_paths AS stored (repository, tree, parent, name, kind, blob, size)
    SELECT added_index.repository, added_index.tree, paths.parent, paths.name, paths.kind, paths.blob, paths.size
    FROM added_index CROSS JOIN paths
    WHERE paths.depth > 0
    ORDER BY paths.parent, paths.name
    ON CONFLICT (repository, tree, parent, name) DO UPDATE SET kind = NULL
    WHERE (stored.kind, stored.blob, stored.size) IS DISTINCT FROM (excluded.kind, excluded.blob, excluded.size)
)
SELECT target FROM changed_ref;
