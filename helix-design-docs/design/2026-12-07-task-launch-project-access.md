# Task launch project access

Date: 2026-12-07.

## Policy

Task execution uses the project's normal access rules. A global administrator
can inspect tasks across the deployment, but the administrator flag is not an
execution grant. Launching, resuming, task-backed session
mutations and runtime dispatch therefore require the caller's ordinary project
access.

Task-stream viewing is separate from execution. Global administrators may read
task and task-backed session streams, but keyboard, mouse, terminal and
container execution still require the caller's ordinary project Write access.
Project-import task seeding and automatic-start triggers use that same
execution permission; they do not inherit the administrator flag.

This keeps one authorization path for project work. It avoids a second
administrator or delegation capability at the task boundary, and keeps
organization and project membership from becoming access to another tenant.
Scoped API keys keep their existing project, organization, task and session
limits.

The project execution policy is owned by the [server authorization
helpers](../../api/pkg/server/authz.go). The `CanLaunchTasks` project response
is computed in the [project handler](../../api/pkg/server/project_handlers.go)
with that same policy and is a display hint only; the task APIs remain the
enforcement boundary.

## Self-service access

When a global administrator can view a project but lacks task-launch access,
the UI shows:

> Add yourself to this project with Write access to launch this task.

The adjacent action uses the existing [project access-grant
flow](../../frontend/src/services/projectAccessGrantService.ts) to add the
current user with the normal `write` role. That flow handles organization
membership when it is required. The UI refetches project rights after the
grant and does not launch a task automatically. The user retries the launch
after the permission check succeeds.

The self-service notice is implemented in the
[task launch access component](../../frontend/src/components/tasks/ProjectTaskLaunchAccessAlert.tsx).

## Runtime boundary

Every runtime path resolves the authoritative task and actual runtime owner.
Automatic wake and fork paths, plus planning and implementation handoffs,
recheck that owner's account and project access before provisioning or
dispatch. A missing task lookup fails closed. These checks prevent a
previously authorized task or session from becoming a way around current
project permissions. The runtime callback is wired by the [spec-driven task
service](../../api/pkg/services/spec_driven_task_service.go).

Sessions can outlive a deleted task. When that happens, a surviving session
uses its persisted project ID and the ordinary project access check; the
session owner shortcut is not restored. Task desktop container controls use
that same session Update authorization, so they do not regain owner or admin
shortcuts or the OrgMembersAccess read downgrade. A missing project ID or any
other lookup failure still fails closed. Background wake, fork and resume paths
remain task-dependent and refuse to provision when the task no longer exists.

Implementation handoffs treat a confirmed account or project access denial as
terminal and record the failure so the task leaves the retry loop. The same
rule applies when planning or Just Do It launch authorization fails: planning
tasks become `spec_failed`, and Just Do It tasks become
`implementation_failed`, with the authorization error visible in task
metadata. Transient launch authorization failures remain in backlog and
retryable; a confirmed missing planning session is also permanent, while
transient implementation handoff failures remain retryable.

Reference repositories remain project attachments governed by the existing
repository and project permissions. Adding an attachment does not implicitly
grant access across organizations or projects; the primary repository still
requires the project write access needed for implementation.

## Verification boundary

Server and service authorization checks, plus frontend component checks, live
alongside their implementations. Local component and browser checks cover the
notice and grant/refetch flow, but do not prove a deployed full desktop launch;
verify deployment separately.
