-- The agent merging, and the global stop (internal/autofix/merge.go) -------
-- (No at-signs or apostrophes in these comments: sqlc rewrites parameters
-- in comments too, and stumbles on quotes.)

-- name: AutonomyStopped :one
select autonomy_stopped from operator_settings;

-- name: OperatorSettings :one
select autonomy_stopped, stopped_reason, stopped_by, stopped_at from operator_settings;

-- name: SetAutonomyStopped :exec
update operator_settings set autonomy_stopped = @stopped, stopped_reason = @reason, stopped_by = @by, stopped_at = @at;

-- name: SetProjectAgentCanMerge :exec
update projects set agent_can_merge = @can_merge where id = @id;

-- name: AgentApproveMerge :one
-- The agent approves a pull request waiting for a merge approval; the daemon
-- then turns on auto-merge, pinned to the reviewed commit.
update autofix_runs
set state = 'merge_approved', merge_approved_by = 'agent', merge_approved_at = @at, updated_at = now()
where id = @id and project_id = @project_id and state = 'awaiting_merge_approval'
returning *;

-- name: CountAgentMergesSince :one
select count(*)::bigint from autofix_runs
where project_id = @project_id and merge_approved_by = 'agent' and merge_approved_at > @since;

-- name: AgentAutoMergeDisabled :execrows
-- The global stop: the daemon turned off GitHub auto-merge on a merge the
-- agent approved, so it waits for an approval again once autonomy resumes.
update autofix_runs
set state = 'awaiting_merge_approval', auto_merge = false, merge_approved_by = '', merge_approved_at = null, updated_at = now()
where id = @id and project_id = @project_id and state = 'pr_opened' and merge_approved_by = 'agent';
