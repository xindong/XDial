#!/usr/bin/env python3
"""Deterministic scanner, fork CI gate, and merge verifier for xindong/XDial PR review.

Design invariants (see docs/agent/pr-review.md):
- Runs strictly from origin/main via a clean ops checkout; never executes PR code.
- Treats PR titles, bodies, diffs, branch names, and comments as untrusted data.
- Paginates all GitHub collections completely and fails closed on any truncation.
- Only accepts structured xdial-review markers authored by the trusted reviewer
  account on the exact current head commit_id.
- Decouples read-only review and product confirmation from pending CI so product
  decisions are never delayed by CI queues.
- Allows --admin merge ONLY for the narrow fork-PR default-CodeQL exception when
  live branch rules and classic branch protection are fetched and positively
  verified satisfied with missing default CodeQL as the sole unsatisfied rule.
"""

from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
from typing import Any
from urllib.parse import quote

DEFAULT_REPO = "xindong/XDial"
LEGACY_LABEL = "review:needs-dash"

RATE_LIMIT_EXIT = 3

HOLD_LABELS = frozenset({"on-hold", "hold", "do-not-merge"})

MANAGED_LABELS: tuple[tuple[str, str, str], ...] = (
    ("review:bug", "0e8a16", "Auto-review classified as bug fix / maintenance"),
    ("review:aligned", "0e8a16", "Organization member change aligned with XDial product principles"),
    ("review:product", "fbca04", "Decision required on product direction or protected boundaries"),
    ("review:changes-requested", "d93f0b", "Waiting on PR author to fix review, CI, or conflicts"),
    ("review:needs-maintainer", "5319e7", "Waiting on maintainer confirmation or decision"),
    ("review:approved", "1d76db", "Review and authorization complete; ready once checks pass"),
    ("review:external", "cfd3d7", "Non-org external fork PR; internal-only repository policy applied"),
    ("on-hold", "6e7781", "Paused; automation must not merge while this label is present"),
)

MANAGED_REVIEW_LABEL_NAMES = frozenset(
    {
        "review:bug",
        "review:aligned",
        "review:product",
        "review:changes-requested",
        "review:needs-maintainer",
        LEGACY_LABEL,
        "review:approved",
    }
)

REQUIRED_CI_JOBS: tuple[str, ...] = (
    "Go (lint + vet + test)",
    "macOS (swift compile + tests)",
    "Android (dual ABI + inspected APK artifacts)",
    "Store package size (iOS)",
    "Store package size (tvOS)",
    "Store package size (macOS)",
    "Linux service package size",
    "Windows (service control plane)",
)

CODEQL_WORKFLOW_NAMES = frozenset({"CodeQL", "CodeQL - Code Quality"})

BOT_REVIEW_WAIT_SECONDS = 60 * 60
CI_STUCK_SECONDS = 30 * 60
MAINTAINER_SLA_SECONDS = 48 * 3600
AUTHOR_REMIND_SLA_SECONDS = 7 * 24 * 3600
AUTHOR_ESCALATE_SLA_SECONDS = 14 * 24 * 3600

TRUSTED_FORK_ASSOCIATIONS = frozenset(
    {"OWNER", "MEMBER", "COLLABORATOR", "CONTRIBUTOR"}
)

APPROVAL_ELIGIBLE_ASSOCIATIONS = frozenset({"OWNER", "MEMBER", "COLLABORATOR"})
INTERNAL_ASSOCIATIONS = APPROVAL_ELIGIBLE_ASSOCIATIONS

VALID_EXTERNAL_PR_POLICIES = frozenset({"hold", "close", "review"})
DEFAULT_EXTERNAL_PR_POLICY = "hold"
EXTERNAL_NOTICE_MARKER = "<!-- xdial-external-notice -->"

# Revisit earlier hand-offs once when the corresponding scope widens.
DELEGATED_SCOPE_VERSION = 3
DELEGATED_FORK_CI_SCOPE_VERSION = 2

MERGEABILITY_SENSITIVE_ACTIONS = frozenset(
    {
        "ready_to_merge",
        "needs_post_approval_finalize",
        "blocked_conflict",
        "blocked_merge_gate",
    }
)

# Branch ruleset types that cannot block an ordinary PR merge commit.
BENIGN_NON_MERGE_RULE_TYPES = frozenset(
    {
        "repository_name",
        "branch_name",
        "tag_name",
        "deletion",
        "creation",
        "non_fast_forward",
    }
)

MAX_GRAPHQL_PAGES = 50
COMPARE_FILES_LIMIT = 300

MARKER_RE = re.compile(
    r"^<!--\s*xdial-review\s+"
    r"head=(?P<head>[0-9a-f]{40})\s+"
    r"base=(?P<base>\S+)\s+"
    r"kind=(?P<kind>bug|aligned|product)\s+"
    r"verdict=(?P<verdict>pass|changes_requested|needs_maintainer|needs_dash)"
    r"(?:\s+decision=(?P<decision>delegated))?\s*"
    r"-->$"
)

SENSITIVE_CI_PREFIXES = (
    ".github/",
    "scripts/",
    "tools/",
    "third_party/",
)

SENSITIVE_CI_EXACT = frozenset(
    {
        "makefile",
        "go.mod",
        "go.sum",
        "go.work",
        "go.work.sum",
        "macos/project.yml",
        "macos/store.yml",
        "ios/project.yml",
        "appletv/project.yml",
    }
)

SENSITIVE_CI_SUFFIXES = (
    ".sh",
    ".py",
    ".js",
    ".mjs",
    ".cjs",
    ".gradle",
    ".gradle.kts",
)

SENSITIVE_CI_BASENAMES = frozenset(
    {
        "makefile",
        "dockerfile",
        "gradlew",
        "gradlew.bat",
        "gradle-wrapper.properties",
        "gradle-wrapper.jar",
        "project.yml",
        "store.yml",
    }
)

PR_FIELDS_FRAGMENT = """
number
title
url
state
isDraft
createdAt
updatedAt
baseRefName
baseRefOid
baseRef { target { oid } }
headRefName
headRefOid
additions
deletions
changedFiles
authorAssociation
isCrossRepository
mergeable
mergeStateStatus
reviewDecision
author { __typename login ... on User { id } }
labels(first: 100) {
  pageInfo { hasNextPage endCursor }
  nodes { name }
}
reviewThreads(first: 100) {
  totalCount
  pageInfo { hasNextPage endCursor }
  nodes { isResolved isOutdated }
}
reviews(first: 100) {
  pageInfo { hasNextPage endCursor }
  nodes {
    fullDatabaseId
    url
    viewerDidAuthor
    state
    body
    submittedAt
    authorAssociation
    author { __typename login ... on User { id } }
    commit { oid }
  }
}
comments(first: 100) {
  pageInfo { hasNextPage endCursor }
  nodes {
    createdAt
    updatedAt
    body
    author { __typename login ... on User { id } }
  }
}
commits(last: 1) {
  nodes {
    commit {
      oid
      committedDate
      pushedDate
      statusCheckRollup {
        state
        contexts(first: 100) {
          pageInfo { hasNextPage endCursor }
          nodes {
            __typename
            ... on CheckRun {
              name
              status
              conclusion
              startedAt
              completedAt
              checkSuite {
                createdAt
                workflowRun { workflow { name } }
              }
            }
            ... on StatusContext {
              context
              state
              createdAt
            }
          }
        }
      }
    }
  }
}
"""

OPEN_PRS_GRAPHQL = f"""
query($owner: String!, $repo: String!, $after: String) {{
  repository(owner: $owner, name: $repo) {{
    pullRequests(states: OPEN, first: 50, after: $after, orderBy: {{field: UPDATED_AT, direction: DESC}}) {{
      pageInfo {{ hasNextPage endCursor }}
      nodes {{
        {PR_FIELDS_FRAGMENT}
      }}
    }}
  }}
}}
"""

SINGLE_PR_GRAPHQL = f"""
query($owner: String!, $repo: String!, $number: Int!) {{
  repository(owner: $owner, name: $repo) {{
    pullRequest(number: $number) {{
      {PR_FIELDS_FRAGMENT}
    }}
  }}
}}
"""

PR_LABELS_PAGE_GRAPHQL = """
query($owner: String!, $repo: String!, $number: Int!, $after: String!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      labels(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes { name }
      }
    }
  }
}
"""

PR_THREADS_PAGE_GRAPHQL = """
query($owner: String!, $repo: String!, $number: Int!, $after: String!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      reviewThreads(first: 100, after: $after) {
        totalCount
        pageInfo { hasNextPage endCursor }
        nodes { isResolved isOutdated }
      }
    }
  }
}
"""

PR_REVIEWS_PAGE_GRAPHQL = """
query($owner: String!, $repo: String!, $number: Int!, $after: String!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      reviews(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          fullDatabaseId
          url
          viewerDidAuthor
          state
          body
          submittedAt
          authorAssociation
          author { __typename login ... on User { id } }
          commit { oid }
        }
      }
    }
  }
}
"""

PR_COMMENTS_PAGE_GRAPHQL = """
query($owner: String!, $repo: String!, $number: Int!, $after: String!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $number) {
      comments(first: 100, after: $after) {
        pageInfo { hasNextPage endCursor }
        nodes {
          createdAt
          updatedAt
          body
          author { __typename login ... on User { id } }
        }
      }
    }
  }
}
"""

COMMIT_CONTEXTS_PAGE_GRAPHQL = """
query($owner: String!, $repo: String!, $oid: GitObjectID!, $after: String!) {
  repository(owner: $owner, name: $repo) {
    object(oid: $oid) {
      ... on Commit {
        statusCheckRollup {
          contexts(first: 100, after: $after) {
            pageInfo { hasNextPage endCursor }
            nodes {
              __typename
              ... on CheckRun {
                name
                status
                conclusion
                startedAt
                completedAt
                checkSuite {
                  createdAt
                  workflowRun { workflow { name } }
                }
              }
              ... on StatusContext {
                context
                state
                createdAt
              }
            }
          }
        }
      }
    }
  }
}
"""


class RateLimitError(RuntimeError):
    """Raised when GitHub API quota is exhausted."""


class CommandError(RuntimeError):
    """Raised when gh CLI fails for a non-rate-limit reason."""


@dataclass(frozen=True)
class ReviewMarker:
    head: str
    base: str
    kind: str
    verdict: str
    review_state: str
    submitted_at: str
    delegated: bool = False


def find_gh_binary() -> str:
    for candidate in (
        os.environ.get("XDIAL_GH_BIN"),
        str(Path.home() / ".local/bin/gh"),
        shutil.which("gh"),
        "/opt/homebrew/bin/gh",
        "/usr/local/bin/gh",
    ):
        if candidate and os.path.isfile(candidate) and os.access(candidate, os.X_OK):
            return candidate
    return "gh"


def run_gh(args: list[str], timeout: int = 90, *, stdin_text: str | None = None) -> str:
    gh = find_gh_binary()
    proc = subprocess.run(
        [gh, *args],
        input=stdin_text,
        capture_output=True,
        text=True,
        timeout=timeout,
    )
    if proc.returncode != 0:
        err = (proc.stderr or proc.stdout or "").strip()
        lower = err.lower()
        if "rate limit" in lower or "secondary rate limit" in lower or "http 429" in lower:
            raise RateLimitError(err)
        raise CommandError(f"gh {' '.join(args[:4])} failed (exit {proc.returncode}): {err}")
    return proc.stdout


def verified_colleague(pr: dict[str, Any]) -> bool:
    """Repository collaboration, aliases and fork CI trust do not establish organization membership."""
    actor = pr.get("author") or {}
    return bool(
        actor.get("__typename") == "User" and actor.get("id") and actor.get("login")
        and pr.get("authorAssociation") in ("MEMBER", "OWNER")
    )


def format_author_display(
    author: str,
    author_association: str,
    author_aliases: dict[str, str] | None = None,
) -> tuple[str | None, str, bool]:
    """Resolve optional local colleague alias and human-readable author display."""
    assoc = (author_association or "").strip().upper()
    is_org_member = assoc in INTERNAL_ASSOCIATIONS
    normalized_aliases = {
        str(k).strip().lower(): str(v).strip()
        for k, v in (author_aliases or {}).items()
        if str(k).strip() and str(v).strip()
    }
    alias = normalized_aliases.get(author.strip().lower())
    if alias:
        display = f"{alias} (@{author}, {assoc or 'UNKNOWN'})"
    elif is_org_member:
        display = f"@{author} (组织成员 {assoc})"
    else:
        display = f"@{author} (外部账号 {assoc or 'NONE'})"
    return alias, display, is_org_member


def external_policy_already_handled(mode: str, labels_lower: set[str]) -> bool:
    return bool(HOLD_LABELS.intersection(labels_lower)) or (
        mode == "hold" and "review:external" in labels_lower
    )


def normalize_external_pr_policy(value: str | None) -> str:
    policy = str(value or DEFAULT_EXTERNAL_PR_POLICY).strip().lower()
    if policy not in VALID_EXTERNAL_PR_POLICIES:
        raise ValueError(
            f"invalid external_pr_policy {policy!r}; expected one of {sorted(VALID_EXTERNAL_PR_POLICIES)}"
        )
    return policy


def run_graphql(query: str, variables: dict[str, Any], timeout: int = 90) -> dict[str, Any]:
    args = ["api", "graphql", "--hostname", "github.com", "-f", f"query={query}"]
    for key, value in variables.items():
        if value is None:
            continue
        if isinstance(value, bool):
            args.extend(["-F", f"{key}={'true' if value else 'false'}"])
        elif isinstance(value, int):
            args.extend(["-F", f"{key}={value}"])
        else:
            args.extend(["-f", f"{key}={value}"])
    data = json.loads(run_gh(args, timeout=timeout))
    if data.get("errors"):
        raise CommandError(f"GraphQL errors: {data['errors']}")
    return data["data"]


def parse_iso8601(value: str | None) -> datetime | None:
    if not value:
        return None
    text = value.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        dt = datetime.fromisoformat(text)
    except ValueError:
        return None
    if dt.tzinfo is None:
        return dt.replace(tzinfo=timezone.utc)
    return dt.astimezone(timezone.utc)


def load_local_config(config_path: str | None) -> dict[str, Any]:
    if not config_path:
        default_path = Path.home() / ".local/state/xdial-pr-review/config.json"
        if not default_path.is_file():
            return {}
        path = default_path
    else:
        path = Path(config_path)
        if not path.is_file():
            return {}
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise ValueError(f"config must be a JSON object: {path}")
    return raw


def parse_review_marker(
    reviews: list[dict[str, Any]],
    *,
    head_sha: str,
    base_ref: str,
    reviewer: str,
    escalation_only: bool = False,
) -> ReviewMarker | None:
    """Return the latest valid marker submitted by reviewer bound to head_sha & base_ref."""
    best: ReviewMarker | None = None
    best_ts = ""
    for review in reviews:
        state = str(review.get("state") or "").upper()
        if state == "PENDING" or not state:
            continue
        author = ((review.get("author") or {}).get("login") or "").strip()
        if author.lower() != reviewer.lower():
            continue
        commit_oid = ((review.get("commit") or {}).get("oid") or "").strip().lower()
        if commit_oid != head_sha.lower():
            continue
        body = str(review.get("body") or "")
        non_empty = [line.strip() for line in body.splitlines() if line.strip()]
        if not non_empty:
            continue
        match = MARKER_RE.match(non_empty[-1])
        if not match:
            continue
        if match.group("head").lower() != head_sha.lower():
            continue
        if match.group("base") != base_ref:
            continue
        verdict = match.group("verdict")
        if verdict == "needs_dash":
            verdict = "needs_maintainer"
        if escalation_only and verdict != "needs_maintainer":
            continue
        submitted_at = str(review.get("submittedAt") or "")
        if best is None or submitted_at >= best_ts:
            best = ReviewMarker(
                head=match.group("head").lower(),
                base=match.group("base"),
                kind=match.group("kind"),
                verdict=verdict,
                review_state=state,
                submitted_at=submitted_at,
                delegated=bool(match.group("decision")) and match.group("kind") == "product" and verdict == "pass",
            )
            best_ts = submitted_at
    return best


def configured_reviewer(config: dict[str, Any], cli_reviewer: str | None) -> str:
    reviewer = str(config.get("reviewer") or cli_reviewer or "").strip()
    if not reviewer:
        raise CommandError("configure the automation login via reviewer or --reviewer")
    return reviewer


def delegation_active(config: dict[str, Any], reviewer: str, maintainers: set[str]) -> bool:
    """A current repository admin may let automation decide product PRs under their own login."""
    return config.get("delegated_decisions") is True and reviewer.lower() in maintainers


def fetch_maintainers(repo: str) -> set[str]:
    """Resolve effective repository admins, including inherited access, on every run."""
    owner, name = repo.split("/", 1)
    after = None
    seen: set[str] = set()
    admins: set[str] = set()
    for _ in range(MAX_GRAPHQL_PAGES):
        data = run_graphql(
            """
            query($owner: String!, $repo: String!, $after: String) {
              repository(owner: $owner, name: $repo) {
                collaborators(affiliation: ALL, first: 100, after: $after) {
                  totalCount pageInfo { hasNextPage endCursor } edges { permission node { login } }
                }
              }
            }
            """,
            {"owner": owner, "repo": name, "after": after},
        )
        conn = (data.get("repository") or {}).get("collaborators") or {}
        for edge in conn.get("edges") or []:
            login = str((edge.get("node") or {}).get("login") or "").strip().lower()
            if not login or not edge.get("permission") or login in seen:
                raise CommandError(f"invalid collaborator data for {repo}")
            seen.add(login)
            if edge["permission"] == "ADMIN":
                admins.add(login)
        info = conn.get("pageInfo") or {}
        if info.get("hasNextPage") is False:
            if admins and len(seen) == conn.get("totalCount"):
                return admins
            break
        after = info.get("endCursor")
        if not after:
            break
    raise CommandError(f"cannot establish complete repository admin list for {repo}")


def author_decision_at(
    pr: dict[str, Any], maintainers: set[str], reviewer: str, now: datetime,
) -> str | None:
    """Recognize only an explicit COMMENT review by this PR's current administrator author."""
    actor = pr.get("author") or {}
    login = (actor.get("login") or "").lower()
    if actor.get("__typename") != "User" or not actor.get("id") or login not in maintainers:
        return None
    sha = (pr.get("headRefOid") or "").lower()
    base = pr.get("baseRefName")
    if not re.fullmatch(r"[a-f0-9]{40}", sha) or not base or "reviews" in detect_pr_truncation(pr):
        return None
    reviews = (pr.get("reviews") or {}).get("nodes") or []
    handoff = parse_review_marker(reviews, head_sha=sha, base_ref=base, reviewer=reviewer, escalation_only=True)
    after = parse_iso8601(handoff.submitted_at) if handoff else None
    created = parse_iso8601(pr.get("createdAt"))
    commits = (pr.get("commits") or {}).get("nodes") or []
    commit = (commits[-1].get("commit") or {}) if commits else {}
    pushed = parse_iso8601(commit.get("pushedDate") or commit.get("committedDate"))
    if commit.get("oid") != sha or not pushed or not created or (handoff and not after):
        return None
    expected = f"<!-- xdial-maintainer-decision head={sha} base={base} decision=merge -->"
    for review in reviews:
        user = review.get("author") or {}
        if (review.get("state") != "COMMENTED" or user.get("__typename") != "User"
                or user.get("id") != actor["id"] or (user.get("login") or "").lower() != login
                or (review.get("commit") or {}).get("oid") != sha):
            continue
        lines = (review.get("body") or "").strip().splitlines()
        if not lines or lines[-1].strip() != expected:
            continue
        submitted = parse_iso8601(review.get("submittedAt"))
        if submitted and max(created, pushed) <= submitted <= now and (not after or submitted > after):
            return review["submittedAt"]
    return None


@dataclass(frozen=True)
class MaintainerDecision:
    approved_at: str | None = None
    changes_requested_at: str | None = None
    incomplete: bool = False

    @property
    def approved(self) -> bool:
        return self.approved_at is not None


def maintainer_decision(
    pr: dict[str, Any], *, maintainers: set[str], reviewer: str, require_manual: bool = False,
    delegated: bool = False,
) -> MaintainerDecision:
    """One admin can approve, but another admin's active objection takes precedence."""
    author = ((pr.get("author") or {}).get("login") or "").lower()
    head_sha = (pr.get("headRefOid") or "").lower()
    base_ref = pr.get("baseRefName") or ""
    reviews = (pr.get("reviews") or {}).get("nodes") or []
    if not author or not head_sha or "reviews" in detect_pr_truncation(pr):
        return MaintainerDecision(incomplete=True)
    # Keep enforcing the hand-off even after the automation posts its final pass.
    escalation = parse_review_marker(
        reviews, head_sha=head_sha, base_ref=base_ref, reviewer=reviewer, escalation_only=True,
    )
    latest: dict[tuple[str, bool], tuple[datetime, str, str]] = {}
    priority = {"APPROVED": 0, "DISMISSED": 1, "CHANGES_REQUESTED": 2}
    for review in reviews:
        state = str(review.get("state") or "").upper()
        if state not in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED"):
            continue
        login = ((review.get("author") or {}).get("login") or "").strip().lower()
        if login == author or login not in maintainers:
            continue
        if ((review.get("commit") or {}).get("oid") or "").lower() != head_sha:
            continue
        # A shared login's automated pass must never override a personal objection.
        own = parse_review_marker([review], head_sha=head_sha, base_ref=base_ref, reviewer=reviewer)
        auto_pass = state in ("APPROVED", "DISMISSED") and own is not None
        # Only a delegated product decision may stand in for the admin's own approval.
        if auto_pass and (require_manual or escalation) and not (delegated and own.delegated):
            continue
        submitted_at = str(review.get("submittedAt") or "")
        timestamp = parse_iso8601(submitted_at)
        if timestamp is None:
            return MaintainerDecision(incomplete=True)
        key = login, auto_pass
        previous = latest.get(key)
        if previous is None or (timestamp, priority[state]) > (previous[0], priority[previous[1]]):
            latest[key] = timestamp, state, submitted_at
    objection = max((entry for entry in latest.values() if entry[1] == "CHANGES_REQUESTED"), default=None)
    if objection:
        return MaintainerDecision(changes_requested_at=objection[2])
    approval = max((entry for entry in latest.values() if entry[1] == "APPROVED"), default=None)
    if approval is None:
        return MaintainerDecision()
    if escalation:
        since = parse_iso8601(escalation.submitted_at)
        if since is None or approval[0] <= since:
            return MaintainerDecision()
    return MaintainerDecision(approved_at=approval[2])


def extract_changed_paths(file_entries: list[dict[str, Any]]) -> list[str]:
    """Extract both current and previous paths so renames cannot hide sensitive files."""
    paths: list[str] = []
    seen: set[str] = set()
    for entry in file_entries:
        if not isinstance(entry, dict):
            continue
        for key in ("filename", "previous_filename"):
            # Preserve exact names for workflow exceptions. Normalize only for denials.
            raw = str(entry.get(key) or "")
            if raw.strip() and raw not in seen:
                seen.add(raw)
                paths.append(raw)
    return paths


def is_sensitive_ci_path(path: str) -> bool:
    normalized = path.strip().replace("\\", "/")
    while normalized.startswith("./"):
        normalized = normalized[2:]
    normalized = normalized.lstrip("/")
    if not normalized:
        return True
    lower = normalized.lower()
    if lower in SENSITIVE_CI_EXACT:
        return True
    for prefix in SENSITIVE_CI_PREFIXES:
        if lower.startswith(prefix):
            return True
    base = lower.rsplit("/", 1)[-1]
    if base in SENSITIVE_CI_BASENAMES:
        return True
    for suffix in SENSITIVE_CI_SUFFIXES:
        if lower.endswith(suffix):
            return True
    return False


def classify_fork_ci_safety(
    *,
    author: str,
    author_association: str,
    changed_files: list[str],
    trusted_fork_authors: set[str] | frozenset[str] = frozenset(),
    files_truncated: bool = False,
) -> tuple[bool, list[str]]:
    """Return (auto_approve_allowed, reasons_if_blocked)."""
    reasons: list[str] = []
    if files_truncated:
        reasons.append("changed file list truncated; cannot verify all paths")
    if not changed_files:
        reasons.append("changed file list unavailable")
    sensitive = [p for p in changed_files if is_sensitive_ci_path(p)]
    if sensitive:
        reasons.append("touches sensitive CI/build/script paths: " + ", ".join(sensitive[:5]))
    assoc = (author_association or "").upper()
    trusted_lower = {a.lower() for a in trusted_fork_authors}
    if assoc not in TRUSTED_FORK_ASSOCIATIONS and author.lower() not in trusted_lower:
        reasons.append(f"untrusted first-time fork author ({author}, association={assoc or 'NONE'})")
    return (len(reasons) == 0, reasons)


def detect_pr_truncation(pr: dict[str, Any]) -> list[str]:
    """Detect any truncated GraphQL connection so merge gates always fail closed."""
    truncated: list[str] = []

    def _check_conn(field_name: str, conn: dict[str, Any] | None) -> None:
        if not isinstance(conn, dict):
            return
        page = conn.get("pageInfo") or {}
        if page.get("hasNextPage") or page.get("hasPreviousPage"):
            truncated.append(field_name)

    _check_conn("labels", pr.get("labels"))

    threads_conn = pr.get("reviewThreads")
    if isinstance(threads_conn, dict):
        page = threads_conn.get("pageInfo") or {}
        nodes = threads_conn.get("nodes") or []
        total = threads_conn.get("totalCount")
        if (
            page.get("hasNextPage")
            or page.get("hasPreviousPage")
            or (isinstance(total, int) and total > len(nodes))
        ):
            truncated.append("reviewThreads")

    _check_conn("reviews", pr.get("reviews"))
    _check_conn("comments", pr.get("comments"))

    commit_nodes = (pr.get("commits") or {}).get("nodes") or []
    commit = (commit_nodes[-1].get("commit") or {}) if commit_nodes else {}
    rollup = commit.get("statusCheckRollup") or {}
    _check_conn("statusCheckRollup.contexts", rollup.get("contexts"))

    return truncated


def summarize_checks(pr: dict[str, Any]) -> dict[str, Any]:
    """Normalize CheckRun / StatusContext nodes on the latest commit."""
    commit_nodes = (pr.get("commits") or {}).get("nodes") or []
    commit = (commit_nodes[-1].get("commit") or {}) if commit_nodes else {}
    rollup = commit.get("statusCheckRollup") or {}
    raw_contexts = (rollup.get("contexts") or {}).get("nodes") or []

    # Deduplicate by (workflow, name) so distinct workflows with identical job names
    # (e.g., CodeQL vs CodeQL - Code Quality) never overwrite each other.
    latest_by_key: dict[tuple[str, str], dict[str, Any]] = {}
    codeql_by_key: dict[tuple[str, str], dict[str, Any]] = {}
    earliest_pending_at: str | None = None
    earliest_ci_suite_created_at: str | None = None
    has_queued_without_timestamp = False

    for ctx in raw_contexts:
        typename = ctx.get("__typename")
        if typename == "CheckRun":
            name = str(ctx.get("name") or "")
            check_suite = ctx.get("checkSuite") or {}
            suite_created_at = check_suite.get("createdAt")
            workflow = str(
                ((check_suite.get("workflowRun") or {}).get("workflow") or {}).get("name")
                or ""
            )
            status = str(ctx.get("status") or "").upper()
            conclusion = str(ctx.get("conclusion") or "").upper()
            started_at = ctx.get("startedAt")
            completed_at = ctx.get("completedAt")
            entry = {
                "name": name,
                "workflow": workflow,
                "status": status,
                "conclusion": conclusion,
                "startedAt": started_at,
                "completedAt": completed_at,
                "suiteCreatedAt": suite_created_at,
            }
            key = (workflow, name)
            ts_new = str(completed_at or started_at or suite_created_at or "")

            prev = latest_by_key.get(key)
            ts_old = str(
                (prev or {}).get("completedAt")
                or (prev or {}).get("startedAt")
                or (prev or {}).get("suiteCreatedAt")
                or ""
            )
            if prev is None or ts_new >= ts_old:
                latest_by_key[key] = entry

            if name == "CodeQL" or workflow in CODEQL_WORKFLOW_NAMES:
                prev_cq = codeql_by_key.get(key)
                ts_cq_old = str(
                    (prev_cq or {}).get("completedAt")
                    or (prev_cq or {}).get("startedAt")
                    or (prev_cq or {}).get("suiteCreatedAt")
                    or ""
                )
                if prev_cq is None or ts_new >= ts_cq_old:
                    codeql_by_key[key] = entry

            if workflow == "CI" and suite_created_at:
                if earliest_ci_suite_created_at is None or suite_created_at < earliest_ci_suite_created_at:
                    earliest_ci_suite_created_at = suite_created_at

            if status != "COMPLETED":
                pending_ts = started_at or suite_created_at
                if pending_ts:
                    if earliest_pending_at is None or pending_ts < earliest_pending_at:
                        earliest_pending_at = pending_ts
                else:
                    has_queued_without_timestamp = True
        elif typename == "StatusContext":
            name = str(ctx.get("context") or "")
            state = str(ctx.get("state") or "").upper()
            created_at = ctx.get("createdAt")
            status = "COMPLETED" if state in ("SUCCESS", "FAILURE", "ERROR") else "IN_PROGRESS"
            conclusion = state if status == "COMPLETED" else ""
            entry = {
                "name": name,
                "workflow": "",
                "status": status,
                "conclusion": conclusion,
                "startedAt": created_at,
                "completedAt": created_at if status == "COMPLETED" else None,
                "suiteCreatedAt": created_at,
            }
            key = ("", name)
            prev = latest_by_key.get(key)
            ts_new = str(created_at or "")
            ts_old = str((prev or {}).get("startedAt") or "")
            if prev is None or ts_new >= ts_old:
                latest_by_key[key] = entry
            if status != "COMPLETED":
                if created_at:
                    if earliest_pending_at is None or created_at < earliest_pending_at:
                        earliest_pending_at = created_at
                else:
                    has_queued_without_timestamp = True

    missing_required: list[str] = []
    pending_required: list[str] = []
    failed_checks: list[str] = []
    pending_other: list[str] = []
    matched_required_keys: set[tuple[str, str]] = set()

    for req_name in REQUIRED_CI_JOBS:
        entry = latest_by_key.get(("CI", req_name))
        matched_key: tuple[str, str] | None = ("CI", req_name) if entry is not None else None
        if entry is None:
            entry = latest_by_key.get(("", req_name))
            if entry is not None:
                matched_key = ("", req_name)
        if entry is None:
            missing_required.append(req_name)
        else:
            if matched_key is not None:
                matched_required_keys.add(matched_key)
            if entry["status"] != "COMPLETED":
                pending_required.append(req_name)
            elif entry["conclusion"] != "SUCCESS":
                failed_checks.append(f"{req_name} ({entry['conclusion'] or entry['status']})")

    for key, entry in latest_by_key.items():
        if key in matched_required_keys:
            continue
        display_name = entry["name"] if not entry["workflow"] else f"{entry['workflow']}/{entry['name']}"
        if entry["status"] != "COMPLETED":
            pending_other.append(entry["name"])
        elif entry["conclusion"] in (
            "FAILURE",
            "TIMED_OUT",
            "ACTION_REQUIRED",
            "CANCELLED",
            "ERROR",
            "STARTUP_FAILURE",
        ):
            failed_checks.append(f"{display_name} ({entry['conclusion']})")

    # Passing check names by raw context name (every workflow entry with that name must pass).
    entries_by_name: dict[str, list[dict[str, Any]]] = {}
    for entry in latest_by_key.values():
        entries_by_name.setdefault(entry["name"], []).append(entry)
    passed_check_names = sorted(
        name
        for name, entries in entries_by_name.items()
        if entries and all(e["status"] == "COMPLETED" and e["conclusion"] == "SUCCESS" for e in entries)
    )

    codeql_checks = list(codeql_by_key.values())
    codeql_failed = [
        c["name"]
        for c in codeql_checks
        if c["status"] == "COMPLETED" and c["conclusion"] not in ("SUCCESS", "SKIPPED", "NEUTRAL")
    ]
    codeql_pending = [c["name"] for c in codeql_checks if c["status"] != "COMPLETED"]

    head_pushed_at = commit.get("pushedDate") or commit.get("committedDate") or pr.get("updatedAt")

    # Determine reliable wait-start timestamp for CI stall detection even when jobs
    # are queued without startedAt or required jobs never spawned at all.
    ci_wait_since: str | None = earliest_pending_at
    if ci_wait_since is None and (missing_required or pending_required or pending_other or has_queued_without_timestamp):
        ci_wait_since = earliest_ci_suite_created_at or head_pushed_at

    all_required_green = (
        len(missing_required) == 0
        and len(pending_required) == 0
        and len(failed_checks) == 0
        and len(pending_other) == 0
    )

    return {
        "all_required_green": all_required_green,
        "missing_required": missing_required,
        "pending_required": pending_required,
        "pending_other": pending_other,
        "failed_checks": failed_checks,
        "passed_check_names": passed_check_names,
        "codeql_present": len(codeql_checks) > 0,
        "codeql_failed": codeql_failed,
        "codeql_pending": codeql_pending,
        "earliest_pending_at": earliest_pending_at,
        "ci_wait_since": ci_wait_since,
        "head_pushed_at": head_pushed_at,
    }


def summarize_bot_reviews(pr: dict[str, Any], head_sha: str) -> dict[str, Any]:
    """Detect whether Greptile / ChatGPT Codex finished reviewing the current head."""
    greptile_done = False
    codex_done = False
    for comment in (pr.get("comments") or {}).get("nodes") or []:
        author = ((comment.get("author") or {}).get("login") or "").lower()
        body = str(comment.get("body") or "")
        if "greptile" in author and head_sha.lower() in body.lower():
            greptile_done = True
        if "codex" in author and head_sha.lower() in body.lower():
            if '"status":"completed"' in body or '"status": "completed"' in body or "Completed" in body:
                codex_done = True
    for review in (pr.get("reviews") or {}).get("nodes") or []:
        author = ((review.get("author") or {}).get("login") or "").lower()
        commit_oid = ((review.get("commit") or {}).get("oid") or "").lower()
        if commit_oid != head_sha.lower():
            continue
        if "greptile" in author:
            greptile_done = True
        if "codex" in author:
            codex_done = True
    return {
        "greptile_done": greptile_done,
        "codex_done": codex_done,
        "any_bot_done": greptile_done or codex_done,
    }


def _collect_eligible_reviewer_states(
    reviews: list[dict[str, Any]],
    *,
    pr_author: str,
    head_sha: str,
    assume_reviewer_approved: bool = False,
    reviewer: str,
) -> tuple[dict[str, str], dict[str, str]]:
    """Return latest decisive review state per eligible reviewer (all commits, current head)."""
    latest_all: dict[str, tuple[str, str]] = {}
    latest_head: dict[str, tuple[str, str]] = {}
    pr_author_lower = pr_author.lower()
    head_lower = head_sha.lower()

    for review in reviews:
        state = str(review.get("state") or "").upper()
        if state not in ("APPROVED", "CHANGES_REQUESTED", "DISMISSED"):
            continue
        login = ((review.get("author") or {}).get("login") or "").strip().lower()
        if not login or login == pr_author_lower:
            continue
        assoc = str(review.get("authorAssociation") or "").upper()
        if assoc not in APPROVAL_ELIGIBLE_ASSOCIATIONS:
            continue
        ts = str(review.get("submittedAt") or "")
        prev_all = latest_all.get(login)
        if prev_all is None or ts >= prev_all[0]:
            latest_all[login] = (ts, state)

        commit_oid = ((review.get("commit") or {}).get("oid") or "").strip().lower()
        if commit_oid == head_lower:
            prev_head = latest_head.get(login)
            if prev_head is None or ts >= prev_head[0]:
                latest_head[login] = (ts, state)

    all_states = {login: state for login, (_, state) in latest_all.items()}
    head_states = {login: state for login, (_, state) in latest_head.items()}

    if assume_reviewer_approved:
        rev_lower = reviewer.lower()
        if rev_lower and rev_lower != pr_author_lower:
            all_states[rev_lower] = "APPROVED"
            head_states[rev_lower] = "APPROVED"

    return all_states, head_states


def rules_require_strict_status_checks(branch_rules: list[dict[str, Any]] | None) -> bool:
    if not branch_rules:
        return False
    return any(
        str(rule.get("type") or "") == "required_status_checks"
        and bool((rule.get("parameters") or {}).get("strict_required_status_checks_policy"))
        for rule in branch_rules
    )


def verify_admin_fork_codeql_rules(
    *,
    branch_rules: list[dict[str, Any]] | None,
    classic_branch_protection: bool | None,
    reviews: list[dict[str, Any]],
    pr_author: str,
    head_sha: str,
    review_decision: str | None,
    unresolved_threads: int,
    checks: dict[str, Any],
    base_behind_by: int | None = None,
    assume_reviewer_approved: bool = False,
    reviewer: str,
) -> list[str]:
    """Verify every active base-branch rule so --admin can ONLY bypass missing fork CodeQL."""
    blockers: list[str] = []

    if branch_rules is None:
        return ["branch rules unavailable; refusing --admin fork-CodeQL bypass"]
    if classic_branch_protection is not False:
        return ["classic branch protection enabled or unverified; refusing --admin fork-CodeQL bypass"]

    decision = (review_decision or "").upper()
    if decision == "CHANGES_REQUESTED":
        blockers.append("GitHub reviewDecision is CHANGES_REQUESTED")
    elif decision == "REVIEW_REQUIRED" and not assume_reviewer_approved:
        blockers.append("GitHub reviewDecision is REVIEW_REQUIRED")

    all_states, head_states = _collect_eligible_reviewer_states(
        reviews,
        pr_author=pr_author,
        head_sha=head_sha,
        assume_reviewer_approved=assume_reviewer_approved,
        reviewer=reviewer,
    )
    active_cr = sorted(login for login, state in all_states.items() if state == "CHANGES_REQUESTED")
    if active_cr:
        blockers.append("active CHANGES_REQUESTED review(s) from: " + ", ".join(active_cr))

    approved_all = sum(1 for state in all_states.values() if state == "APPROVED")
    approved_on_head = sum(1 for state in head_states.values() if state == "APPROVED")
    passed_names = set(checks.get("passed_check_names") or [])
    has_codeql_gap_rule = False

    for rule in branch_rules:
        rtype = str(rule.get("type") or "")
        params = rule.get("parameters") or {}

        if rtype in BENIGN_NON_MERGE_RULE_TYPES:
            continue
        if rtype == "code_scanning":
            tools = params.get("code_scanning_tools") or []
            if not tools:
                blockers.append("code_scanning rule has empty tool list")
                continue
            non_codeql = [str(t.get("tool") or "") for t in tools if str(t.get("tool") or "") != "CodeQL"]
            if non_codeql:
                blockers.append("code_scanning requires non-CodeQL tool(s): " + ", ".join(non_codeql))
            else:
                has_codeql_gap_rule = True
        elif rtype == "code_quality":
            has_codeql_gap_rule = True
        elif rtype == "pull_request":
            allowed_methods = params.get("allowed_merge_methods")
            if allowed_methods is not None and "merge" not in allowed_methods:
                blockers.append("pull_request rule disallows merge commits")
            if params.get("require_code_owner_review"):
                blockers.append("pull_request rule requires code owner review")
            if params.get("required_reviewers"):
                blockers.append("pull_request rule requires specific reviewers")
            if params.get("require_last_push_approval"):
                blockers.append("pull_request rule requires last-push approval (unverified)")
            if params.get("required_review_thread_resolution") and unresolved_threads > 0:
                blockers.append(f"{unresolved_threads} unresolved review thread(s)")
            known_pr_require_keys = {
                "required_approving_review_count",
                "required_reviewers",
                "require_code_owner_review",
                "require_last_push_approval",
                "required_review_thread_resolution",
                "require_extra_approval_for_unattributed_changes",
            }
            for k, v in params.items():
                if k.startswith("require") and k not in known_pr_require_keys and v:
                    blockers.append(f"unsupported pull_request requirement: {k}")

            req_count = int(params.get("required_approving_review_count") or 0)
            if params.get("require_extra_approval_for_unattributed_changes"):
                req_count += 1
            actual_count = approved_on_head if params.get("dismiss_stale_reviews_on_push") else approved_all
            if actual_count < req_count:
                blockers.append(f"pull_request rule requires {req_count} eligible approval(s), found {actual_count}")
        elif rtype == "required_status_checks":
            if params.get("strict_required_status_checks_policy"):
                if base_behind_by != 0:
                    blockers.append(
                        f"strict_required_status_checks_policy requires head to include latest base "
                        f"(behind_by={base_behind_by})"
                    )
            for item in params.get("required_status_checks") or []:
                ctx = str(item.get("context") or "").strip()
                if ctx and ctx not in passed_names:
                    blockers.append(f"required status check not passing: {ctx}")
        else:
            blockers.append(f"unsupported branch rule blocks --admin bypass: {rtype or 'unknown'}")

    if not has_codeql_gap_rule:
        blockers.append("no CodeQL/code_quality rule on base branch; BLOCKED cause is not fork CodeQL")

    return blockers


def compute_merge_eligibility(
    *,
    pr_state: str,
    is_draft: bool,
    author: str,
    base_ref: str,
    from_fork: bool,
    mergeable: str,
    merge_state_status: str,
    labels: set[str],
    unresolved_threads: int,
    checks: dict[str, Any],
    marker: ReviewMarker | None,
    decision: MaintainerDecision,
    requires_decision: bool,
    author_decided: bool,
    bots_settled: bool,
    reviews: list[dict[str, Any]] | None = None,
    head_sha: str = "",
    review_decision: str | None = None,
    truncated_fields: list[str] | None = None,
    branch_rules: list[dict[str, Any]] | None = None,
    classic_branch_protection: bool | None = None,
    base_behind_by: int | None = None,
    reviewer: str,
) -> dict[str, Any]:
    """Determine whether a PR can merge right now and whether narrow fork-CodeQL bypass applies."""
    blockers: list[str] = []

    if pr_state.upper() != "OPEN":
        blockers.append(f"PR state is {pr_state}")
    if is_draft:
        blockers.append("PR is draft")
    if author.lower() == reviewer.lower() and not author_decided:
        blockers.append("PR authored by reviewer")
    if base_ref != "main":
        blockers.append(f"base branch is {base_ref!r} (auto-merge only targets main)")
    if truncated_fields:
        blockers.append("incomplete GitHub data (truncated: " + ", ".join(truncated_fields) + ")")
    held = sorted(HOLD_LABELS.intersection({lbl.lower() for lbl in labels}))
    if held:
        blockers.append(f"hold label present: {', '.join(held)}")
    if unresolved_threads > 0:
        blockers.append(f"{unresolved_threads} unresolved review thread(s)")
    if mergeable.upper() != "MERGEABLE":
        blockers.append(f"mergeable={mergeable}")
    if not checks["all_required_green"]:
        if checks["failed_checks"]:
            blockers.append("failed checks: " + ", ".join(checks["failed_checks"]))
        if checks["missing_required"]:
            blockers.append("missing required CI jobs: " + ", ".join(checks["missing_required"]))
        if checks["pending_required"] or checks["pending_other"]:
            pending = checks["pending_required"] + checks["pending_other"]
            blockers.append("pending checks: " + ", ".join(pending))

    if decision.incomplete:
        blockers.append("incomplete maintainer review data")
    if decision.changes_requested_at:
        blockers.append("active maintainer CHANGES_REQUESTED on current head")
    if (author_decided or marker) and not bots_settled:
        blockers.append("waiting for bot reviews")
    if author_decided:
        if review_decision not in (None, "APPROVED"):
            blockers.append(f"GitHub reviewDecision={review_decision}")
        if marker and marker.verdict == "changes_requested":
            blockers.append("reviewer requested changes")
    elif marker is None:
        blockers.append("missing valid xdial-review marker on current head")
    elif marker.verdict != "pass":
        blockers.append(f"review verdict is {marker.verdict}")
    elif marker.kind == "aligned" and marker.review_state != "APPROVED":
        blockers.append("aligned pass requires an active APPROVED review")
    elif requires_decision and not decision.approved:
        blockers.append("escalated PR lacks maintainer APPROVED review on current head")

    # Narrow fork-CodeQL exception:
    # Only when every substantive gate above passed, PR is from a fork, GitHub
    # did not run default CodeQL on the fork PR, maintainer has APPROVED this head,
    # AND live branch rules + classic branch protection confirm no other rule is unsatisfied.
    merge_mode = "blocked"
    needs_approval_only = False
    if not blockers:
        ms = merge_state_status.upper()
        if ms == "CLEAN":
            merge_mode = "normal"
        elif ms == "BLOCKED" and not author_decided:
            if (
                from_fork
                and not checks["codeql_present"]
                and not checks["codeql_failed"]
                and not checks["codeql_pending"]
            ):
                if decision.approved:
                    rule_blockers = verify_admin_fork_codeql_rules(
                        branch_rules=branch_rules,
                        classic_branch_protection=classic_branch_protection,
                        reviews=reviews or [],
                        pr_author=author,
                        head_sha=head_sha,
                        review_decision=review_decision,
                        unresolved_threads=unresolved_threads,
                        checks=checks,
                        base_behind_by=base_behind_by,
                        assume_reviewer_approved=False,
                        reviewer=reviewer,
                    )
                    if not rule_blockers:
                        merge_mode = "admin_fork_codeql"
                    else:
                        blockers.extend(rule_blockers)
                else:
                    simulated_blockers = verify_admin_fork_codeql_rules(
                        branch_rules=branch_rules,
                        classic_branch_protection=classic_branch_protection,
                        reviews=reviews or [],
                        pr_author=author,
                        head_sha=head_sha,
                        review_decision=review_decision,
                        unresolved_threads=unresolved_threads,
                        checks=checks,
                        base_behind_by=base_behind_by,
                        assume_reviewer_approved=True,
                        reviewer=reviewer,
                    )
                    if not simulated_blockers:
                        needs_approval_only = True
                        blockers.append("needs APPROVE review on current head before fork-CodeQL merge")
                    else:
                        blockers.extend(simulated_blockers)
                        blockers.append("needs APPROVE review on current head before fork-CodeQL merge")
            else:
                blockers.append(
                    f"mergeStateStatus=BLOCKED (from_fork={from_fork}, codeql_present={checks['codeql_present']})"
                )
        else:
            blockers.append(f"mergeStateStatus={merge_state_status}")

    return {
        "eligible": len(blockers) == 0 and merge_mode in ("normal", "admin_fork_codeql"),
        "merge_mode": merge_mode,
        "needs_approval_only": needs_approval_only,
        "blockers": blockers,
    }


def evaluate_sla(
    *,
    action: str,
    now: datetime,
    anchor_time: datetime | None,
    checks: dict[str, Any],
    action_required_runs: list[dict[str, Any]],
    needs_maintainer_label_present: bool = False,
) -> list[dict[str, Any]]:
    """Compute SLA flags for stalled PRs so no PR stalls silently."""
    alerts: list[dict[str, Any]] = []

    if action in ("draft", "on_hold", "external_pr_hold", "external_pr_close", "waiting_mergeable"):
        return alerts

    if action_required_runs:
        oldest = min(
            (parse_iso8601(r.get("created_at")) for r in action_required_runs),
            default=None,
            key=lambda d: d or now,
        )
        if action == "needs_maintainer_ci_approval" and needs_maintainer_label_present:
            if oldest and (now - oldest).total_seconds() >= MAINTAINER_SLA_SECONDS:
                alerts.append(
                    {
                        "kind": "maintainer_sla_48h",
                        "age_hours": round((now - oldest).total_seconds() / 3600, 1),
                    }
                )
        elif oldest and (now - oldest).total_seconds() >= CI_STUCK_SECONDS:
            alerts.append(
                {
                    "kind": "ci_action_required_stale",
                    "age_hours": round((now - oldest).total_seconds() / 3600, 1),
                }
            )

    if (
        action in ("waiting_ci", "waiting_bots", "needs_maintainer")
        and not action_required_runs
        and not checks["all_required_green"]
        and not checks["failed_checks"]
    ):
        wait_since = (
            parse_iso8601(checks.get("ci_wait_since"))
            or parse_iso8601(checks.get("head_pushed_at"))
            or anchor_time
        )
        if wait_since and (now - wait_since).total_seconds() >= CI_STUCK_SECONDS:
            alerts.append(
                {
                    "kind": "ci_pending_stale",
                    "age_hours": round((now - wait_since).total_seconds() / 3600, 1),
                }
            )

    if anchor_time is None:
        return alerts

    age_sec = (now - anchor_time).total_seconds()
    if action == "needs_maintainer" and age_sec >= MAINTAINER_SLA_SECONDS:
        alerts.append({"kind": "maintainer_sla_48h", "age_hours": round(age_sec / 3600, 1)})
    elif action in ("waiting_author", "blocked_conflict", "blocked_ci_failed"):
        if age_sec >= AUTHOR_ESCALATE_SLA_SECONDS:
            alerts.append({"kind": "author_sla_14d", "age_hours": round(age_sec / 3600, 1)})
        elif age_sec >= AUTHOR_REMIND_SLA_SECONDS:
            alerts.append({"kind": "author_sla_7d", "age_hours": round(age_sec / 3600, 1)})

    return alerts


def evaluate_pr(
    pr: dict[str, Any],
    *,
    action_required_runs: list[dict[str, Any]] | None = None,
    changed_files: list[str] | None = None,
    files_truncated: bool = False,
    trusted_fork_authors: set[str] | frozenset[str] = frozenset(),
    author_aliases: dict[str, str] | None = None,
    external_pr_policy: str = DEFAULT_EXTERNAL_PR_POLICY,
    branch_rules: list[dict[str, Any]] | None = None,
    classic_branch_protection: bool | None = None,
    base_behind_by: int | None = None,
    reviewer: str,
    maintainers: set[str],
    delegated: bool = False,
    now: datetime | None = None,
) -> dict[str, Any]:
    """Evaluate a single open PR into a deterministic state, action, SLA, and fingerprint."""
    now = now or datetime.now(timezone.utc)
    policy = normalize_external_pr_policy(external_pr_policy)
    action_required_runs = [
        r for r in (action_required_runs or []) if str(r.get("name") or "") != "Claude PR Review"
    ]
    changed_files = changed_files or []

    number = int(pr["number"])
    author = ((pr.get("author") or {}).get("login") or "").strip()
    base_ref = str(pr.get("baseRefName") or "")
    head_sha = str(pr.get("headRefOid") or "").lower()
    additions = int(pr.get("additions") or 0)
    deletions = int(pr.get("deletions") or 0)
    changed_files_count = int(pr.get("changedFiles") or 0)
    is_draft = bool(pr.get("isDraft"))
    from_fork = bool(pr.get("isCrossRepository"))
    mergeable = str(pr.get("mergeable") or "UNKNOWN")
    merge_state_status = str(pr.get("mergeStateStatus") or "UNKNOWN")
    review_decision = pr.get("reviewDecision")
    author_association = str(pr.get("authorAssociation") or "")
    author_alias, author_display, is_org_member = format_author_display(
        author, author_association, author_aliases
    )
    trusted_lower = {a.lower() for a in trusted_fork_authors}
    labels = {str(n["name"]) for n in ((pr.get("labels") or {}).get("nodes") or []) if n.get("name")}
    labels_lower = {lbl.lower() for lbl in labels}
    held = sorted(HOLD_LABELS.intersection(labels_lower))
    needs_maintainer_label_present = bool({"review:needs-maintainer", LEGACY_LABEL} & labels_lower)

    truncated_fields = detect_pr_truncation(pr)
    threads = (pr.get("reviewThreads") or {}).get("nodes") or []
    unresolved_threads = sum(1 for t in threads if not t.get("isResolved"))

    reviews = (pr.get("reviews") or {}).get("nodes") or []
    marker = parse_review_marker(reviews, head_sha=head_sha, base_ref=base_ref, reviewer=reviewer)
    escalation = parse_review_marker(
        reviews, head_sha=head_sha, base_ref=base_ref, reviewer=reviewer, escalation_only=True,
    )
    colleague = verified_colleague(pr)
    requires_decision = bool(
        escalation or (marker and marker.kind == "product")
        or (marker and marker.kind == "aligned" and not colleague)
    )
    decision = maintainer_decision(
        pr, maintainers=maintainers, reviewer=reviewer, require_manual=requires_decision, delegated=delegated,
    )
    # Merge-only consent never grants fork CI approval or an admin merge exception.
    self_approval = author_decision_at(pr, maintainers, reviewer, now)
    if decision.changes_requested_at or decision.incomplete:
        self_approval = None
    maintainer_approved = decision.approved or bool(self_approval)
    maintainer_approved_at = self_approval or decision.approved_at
    checks = summarize_checks(pr)
    bots = summarize_bot_reviews(pr, head_sha)
    blocking_action_required = action_required_runs if checks["missing_required"] else []

    head_pushed_at = parse_iso8601(checks.get("head_pushed_at")) or parse_iso8601(pr.get("updatedAt"))
    head_age_sec = (now - head_pushed_at).total_seconds() if head_pushed_at else BOT_REVIEW_WAIT_SECONDS
    # Both bots must finish on this head, but an offline bot never blocks forever.
    bots_settled = (bots["greptile_done"] and bots["codex_done"]) or head_age_sec >= BOT_REVIEW_WAIT_SECONDS
    # One predicate for "a review session could approve this head right now": the gates
    # post-review enforces (complete data, mergeable, no open threads, CI green) plus settled bots.
    # The one-time delegated wake fires on this and nothing else, so it is never spent early.
    approvable_now = (
        not truncated_fields and mergeable.upper() == "MERGEABLE" and unresolved_threads == 0
        and checks["all_required_green"] and bots_settled
    )

    fork_ci_safe: bool | None = None
    fork_ci_block_reasons: list[str] = []
    if blocking_action_required:
        fork_ci_safe, fork_ci_block_reasons = classify_fork_ci_safety(
            author=author,
            author_association=author_association,
            changed_files=changed_files,
            trusted_fork_authors=trusted_fork_authors,
            files_truncated=files_truncated,
        )

    merge_check = compute_merge_eligibility(
        pr_state=str(pr.get("state") or "OPEN"),
        is_draft=is_draft,
        author=author,
        base_ref=base_ref,
        from_fork=from_fork,
        mergeable=mergeable,
        merge_state_status=merge_state_status,
        labels=labels,
        unresolved_threads=unresolved_threads,
        checks=checks,
        marker=marker,
        decision=decision,
        requires_decision=requires_decision,
        author_decided=bool(self_approval),
        bots_settled=bots_settled,
        reviews=reviews,
        head_sha=head_sha,
        review_decision=review_decision,
        truncated_fields=truncated_fields,
        branch_rules=branch_rules,
        classic_branch_protection=classic_branch_protection,
        base_behind_by=base_behind_by,
        reviewer=reviewer,
    )

    action: str
    needs_agent: bool
    wake_once = False
    needs_external_action = False
    reason: str
    anchor_time: datetime | None = head_pushed_at

    is_untrusted_external_fork = (
        from_fork
        and not is_org_member
        and author.lower() not in trusted_lower
        and marker is None
        and not maintainer_approved
        and not decision.changes_requested_at
        and not decision.incomplete
    )

    if is_draft:
        action = "draft"
        needs_agent = False
        reason = "PR is draft; waiting for ready_for_review"
    elif held:
        action = "on_hold"
        needs_agent = False
        reason = f"held by label: {', '.join(held)}"
    elif (
        policy in ("hold", "close")
        and is_untrusted_external_fork
        and not external_policy_already_handled(policy, labels_lower)
    ):
        action = "external_pr_close" if policy == "close" else "external_pr_hold"
        needs_agent = False
        needs_external_action = True
        reason = (
            f"non-org external fork PR ({author}, association={author_association or 'NONE'}); "
            f"internal-only repository policy={policy}"
        )
    elif decision.incomplete and marker is None:
        action = "blocked_merge_gate"
        needs_agent = True
        reason = "incomplete maintainer review data"
    elif decision.changes_requested_at:
        action = "waiting_author"
        needs_agent = False
        reason = "maintainer requested changes on current head; waiting for author update"
        anchor_time = parse_iso8601(decision.changes_requested_at) or anchor_time
    elif blocking_action_required:
        # A hand-off made before delegation was enabled gets one fresh look.
        wake_for_delegation = delegated and colleague and base_ref == "main"
        if fork_ci_safe:
            action = "needs_ci_approval"
            needs_agent = True
            reason = f"{len(blocking_action_required)} safe fork workflow run(s) waiting for CI approval"
        else:
            action = "needs_maintainer_ci_approval"
            already_escalated = needs_maintainer_label_present or (marker is not None and marker.verdict == "needs_maintainer")
            needs_agent = not already_escalated or wake_for_delegation
            wake_once = already_escalated and wake_for_delegation
            reason = "fork CI requires maintainer approval: " + "; ".join(fork_ci_block_reasons)
    elif mergeable.upper() == "CONFLICTING":
        # Authors resolve conflicts on their own; only the author SLA speaks up.
        action = "blocked_conflict"
        needs_agent = False
        reason = "PR has merge conflicts with base branch; waiting for author"
        if marker and marker.submitted_at:
            anchor_time = parse_iso8601(marker.submitted_at) or anchor_time
    elif self_approval:
        needs_agent = merge_check["eligible"]
        if needs_agent:
            action, reason = "ready_to_merge", "administrator author explicitly approved this head"
        elif checks["failed_checks"]:
            action, reason = "blocked_ci_failed", "CI failed; waiting for author"
        elif not checks["all_required_green"]:
            action, reason = "waiting_ci", "waiting for CI"
        elif not bots_settled:
            action, reason = "waiting_bots", "waiting for bot reviews"
        elif unresolved_threads > 0 or (marker and marker.verdict == "changes_requested"):
            action, reason = "waiting_author", "outstanding review feedback"
        else:
            action, reason = "blocked_merge_gate", "; ".join(merge_check["blockers"])
    elif marker is None:
        # The final review only starts after the author has cleared every CI failure
        # and reviewer thread and the bots have finished. Until then stay silent and
        # let the author SLA reminders handle stalls.
        if checks["failed_checks"]:
            action = "blocked_ci_failed"
            needs_agent = False
            reason = "CI failed; waiting for author: " + ", ".join(checks["failed_checks"])
        elif unresolved_threads > 0:
            action = "waiting_author"
            needs_agent = False
            reason = f"{unresolved_threads} unresolved review thread(s); waiting for author"
        elif not checks["all_required_green"]:
            action = "waiting_ci"
            needs_agent = False
            pending = checks["pending_required"] + checks["pending_other"] + checks["missing_required"]
            reason = "waiting for CI before final review: " + ", ".join(pending[:5])
        elif not bots_settled:
            action = "waiting_bots"
            needs_agent = False
            reason = "waiting for Greptile/Codex to finish reviewing the current head"
        else:
            action = "needs_review"
            needs_agent = True
            reason = "CI green, bot reviews finished and all threads resolved; ready for final review"
    elif marker.verdict == "changes_requested":
        action = "waiting_author"
        needs_agent = False
        reason = "changes requested on current head; waiting for author update"
        anchor_time = parse_iso8601(marker.submitted_at) or anchor_time
    elif marker.verdict == "needs_maintainer":
        if not maintainer_approved:
            action = "needs_maintainer"
            # First transition notifies when marker is posted; SLA re-triggers at 48h.
            # Under delegation the earlier hand-off is looked at once, whatever reminders were sent.
            wake_once = delegated and colleague and base_ref == "main" and approvable_now
            needs_agent = wake_once
            reason = "product/boundary change waiting for maintainer confirmation"
            anchor_time = parse_iso8601(marker.submitted_at) or anchor_time
        elif checks["failed_checks"]:
            action = "blocked_ci_failed"
            needs_agent = False
            reason = "maintainer approved, but CI failed; waiting for author: " + ", ".join(checks["failed_checks"])
            anchor_time = parse_iso8601(maintainer_approved_at) or parse_iso8601(marker.submitted_at) or anchor_time
        elif not checks["all_required_green"]:
            action = "waiting_ci"
            needs_agent = False
            pending = checks["pending_required"] + checks["pending_other"] + checks["missing_required"]
            reason = "maintainer approved; waiting for CI: " + ", ".join(pending[:5])
        else:
            action = "needs_post_approval_finalize"
            needs_agent = True
            reason = "maintainer approved on current head and CI is green; ready to finalize and merge"
    elif marker.verdict == "pass":
        if requires_decision and not maintainer_approved:
            action = "needs_maintainer"
            needs_agent = True
            reason = "escalated PR marked pass without maintainer APPROVED review on current head"
        elif base_ref != "main":
            action = "needs_maintainer"
            needs_agent = True
            reason = f"base branch is {base_ref}; escalate to maintainer instead of auto-merging"
        elif checks["failed_checks"]:
            action = "blocked_ci_failed"
            needs_agent = False
            reason = "CI failed; waiting for author: " + ", ".join(checks["failed_checks"])
            anchor_time = parse_iso8601(marker.submitted_at) or anchor_time
        elif not checks["all_required_green"]:
            action = "waiting_ci"
            needs_agent = False
            pending = checks["pending_required"] + checks["pending_other"] + checks["missing_required"]
            reason = "review passed; waiting for CI: " + ", ".join(pending[:5])
        elif unresolved_threads > 0:
            action = "waiting_author"
            needs_agent = False
            reason = f"{unresolved_threads} unresolved review thread(s) remaining"
            anchor_time = parse_iso8601(marker.submitted_at) or anchor_time
        elif not bots_settled:
            action, needs_agent, reason = "waiting_bots", False, "waiting for bot reviews"
        elif merge_check["eligible"]:
            action = "ready_to_merge"
            needs_agent = True
            reason = f"all gates satisfied ({merge_check['merge_mode']})"
        elif merge_check["needs_approval_only"] and reviewer.lower() not in maintainers:
            action = "needs_maintainer"
            needs_agent = not needs_maintainer_label_present
            reason = "fork-CodeQL exception requires repository admin approval on current head"
        elif merge_check["needs_approval_only"] and marker.kind in ("bug", "aligned"):
            action = "ready_to_merge"
            needs_agent = True
            reason = f"{marker.kind} PR passed review and CI; needs APPROVE on head then fork-CodeQL merge"
        elif mergeable.upper() == "UNKNOWN" and merge_check["blockers"] == ["mergeable=UNKNOWN"]:
            action = "waiting_mergeable"
            needs_agent = False
            reason = "GitHub is still computing mergeability for current head"
        else:
            action = "blocked_merge_gate"
            needs_agent = True
            reason = "merge gate blocked: " + "; ".join(merge_check["blockers"])
    else:
        action = "needs_review"
        needs_agent = True
        reason = f"unhandled marker verdict: {marker.verdict}"

    base_needs_agent = needs_agent
    retryable = base_needs_agent and action != "blocked_merge_gate" and not wake_once

    sla_alerts = evaluate_sla(
        action=action,
        now=now,
        anchor_time=anchor_time,
        checks=checks,
        action_required_runs=blocking_action_required,
        needs_maintainer_label_present=needs_maintainer_label_present,
    )
    sla_kinds = sorted({a["kind"] for a in sla_alerts})
    if sla_kinds:
        needs_agent = True

    # Only include GitHub's mergeable/mergeStateStatus in the fingerprint when the
    # action actually depends on mergeability, so pushes to main flipping
    # MERGEABLE <-> UNKNOWN never churn waiting/needs_maintainer/SLA fingerprints.
    include_merge_state = action in MERGEABILITY_SENSITIVE_ACTIONS
    fingerprint_payload = {
        "number": number,
        "head_sha": head_sha,
        "base_ref": base_ref,
        "is_draft": is_draft,
        "action": action,
        "marker": (
            {
                "kind": marker.kind,
                "verdict": marker.verdict,
                "review_state": marker.review_state,
            }
            if marker
            else None
        ),
        "maintainer_approved": maintainer_approved,
        "author_decision_at": self_approval,
        "unresolved_threads": unresolved_threads,
        "mergeable": mergeable if include_merge_state else None,
        "merge_state_status": merge_state_status if include_merge_state else None,
        "truncated_fields": truncated_fields,
        "action_required_run_ids": sorted(int(r["id"]) for r in blocking_action_required if "id" in r),
        "sla_kinds": sla_kinds,
    }
    if wake_once:
        fingerprint_payload["delegated_wake"] = (
            DELEGATED_FORK_CI_SCOPE_VERSION if action == "needs_maintainer_ci_approval" else DELEGATED_SCOPE_VERSION
        )
    fingerprint = hashlib.sha256(
        json.dumps(fingerprint_payload, sort_keys=True).encode("utf-8")
    ).hexdigest()[:16]

    return {
        "number": number,
        "url": pr.get("url") or f"https://github.com/{DEFAULT_REPO}/pull/{number}",
        "author": author,
        "author_alias": author_alias,
        "author_display": author_display,
        "author_association": author_association,
        "is_org_member": is_org_member,
        "verified_colleague": colleague,
        "base_ref": base_ref,
        "head_sha": head_sha,
        "additions": additions,
        "deletions": deletions,
        "changed_files_count": changed_files_count,
        "is_draft": is_draft,
        "from_fork": from_fork,
        "labels": sorted(labels),
        "unresolved_threads": unresolved_threads,
        "truncated_fields": truncated_fields,
        "mergeable": mergeable,
        "merge_state_status": merge_state_status,
        "review_decision": review_decision,
        "checks": checks,
        "bots": bots,
        "marker": (
            {
                "head": marker.head,
                "base": marker.base,
                "kind": marker.kind,
                "verdict": marker.verdict,
                "review_state": marker.review_state,
                "submitted_at": marker.submitted_at,
                "delegated": marker.delegated,
            }
            if marker
            else None
        ),
        "delegated_decisions": delegated,
        "maintainer_approved_on_head": maintainer_approved,
        "author_decision_at": self_approval,
        "maintainer_approved_at": maintainer_approved_at,
        "action_required_runs": [
            {"id": r["id"], "name": r.get("name"), "created_at": r.get("created_at")}
            for r in blocking_action_required
        ],
        "fork_ci_safe": fork_ci_safe,
        "fork_ci_block_reasons": fork_ci_block_reasons,
        "merge_eligibility": merge_check,
        "action": action,
        "base_needs_agent": base_needs_agent,
        "needs_agent": needs_agent,
        "needs_external_action": needs_external_action,
        "retryable": retryable,
        "reason": reason,
        "sla_alerts": sla_alerts,
        "fingerprint": fingerprint,
    }


def _paginate_pr_connection(
    owner: str,
    name: str,
    number: int,
    query: str,
    field: str,
    conn: dict[str, Any] | None,
) -> None:
    """Fetch remaining pages for a PR GraphQL connection in place."""
    if not isinstance(conn, dict):
        return
    page = conn.get("pageInfo") or {}
    nodes = list(conn.get("nodes") or [])
    for _ in range(MAX_GRAPHQL_PAGES):
        if not page.get("hasNextPage"):
            break
        cursor = page.get("endCursor")
        if not cursor:
            break
        data = run_graphql(
            query,
            {"owner": owner, "repo": name, "number": number, "after": cursor},
        )
        next_conn = ((data.get("repository") or {}).get("pullRequest") or {}).get(field) or {}
        nodes.extend(next_conn.get("nodes") or [])
        if "totalCount" in next_conn:
            conn["totalCount"] = next_conn["totalCount"]
        page = next_conn.get("pageInfo") or {}
    conn["nodes"] = nodes
    conn["pageInfo"] = page


def _paginate_commit_contexts(
    owner: str,
    name: str,
    commit_oid: str,
    contexts_conn: dict[str, Any] | None,
) -> None:
    """Fetch remaining pages for Commit.statusCheckRollup.contexts in place."""
    if not isinstance(contexts_conn, dict) or not commit_oid:
        return
    page = contexts_conn.get("pageInfo") or {}
    nodes = list(contexts_conn.get("nodes") or [])
    for _ in range(MAX_GRAPHQL_PAGES):
        if not page.get("hasNextPage"):
            break
        cursor = page.get("endCursor")
        if not cursor:
            break
        data = run_graphql(
            COMMIT_CONTEXTS_PAGE_GRAPHQL,
            {"owner": owner, "repo": name, "oid": commit_oid, "after": cursor},
        )
        obj = (data.get("repository") or {}).get("object") or {}
        next_conn = ((obj.get("statusCheckRollup") or {}).get("contexts")) or {}
        nodes.extend(next_conn.get("nodes") or [])
        page = next_conn.get("pageInfo") or {}
    contexts_conn["nodes"] = nodes
    contexts_conn["pageInfo"] = page


def hydrate_pr_connections(repo: str, pr: dict[str, Any]) -> dict[str, Any]:
    """Paginate every truncated connection on a PR so no labels/threads/reviews/checks are missed."""
    owner, name = repo.split("/", 1)
    number = int(pr["number"])
    _paginate_pr_connection(owner, name, number, PR_LABELS_PAGE_GRAPHQL, "labels", pr.get("labels"))
    _paginate_pr_connection(
        owner, name, number, PR_THREADS_PAGE_GRAPHQL, "reviewThreads", pr.get("reviewThreads")
    )
    _paginate_pr_connection(owner, name, number, PR_REVIEWS_PAGE_GRAPHQL, "reviews", pr.get("reviews"))
    _paginate_pr_connection(owner, name, number, PR_COMMENTS_PAGE_GRAPHQL, "comments", pr.get("comments"))

    commit_nodes = (pr.get("commits") or {}).get("nodes") or []
    if commit_nodes:
        commit = commit_nodes[-1].get("commit") or {}
        commit_oid = str(commit.get("oid") or pr.get("headRefOid") or "")
        rollup = commit.get("statusCheckRollup") or {}
        _paginate_commit_contexts(owner, name, commit_oid, rollup.get("contexts"))
    return pr


def fetch_open_prs(repo: str) -> list[dict[str, Any]]:
    owner, name = repo.split("/", 1)
    prs: list[dict[str, Any]] = []
    after: str | None = None
    for _ in range(MAX_GRAPHQL_PAGES):
        data = run_graphql(
            OPEN_PRS_GRAPHQL,
            {"owner": owner, "repo": name, "after": after},
        )
        conn = data["repository"]["pullRequests"]
        prs.extend(conn.get("nodes") or [])
        page = conn.get("pageInfo") or {}
        if not page.get("hasNextPage"):
            break
        after = page.get("endCursor")
    else:
        raise CommandError(f"open PR list in {repo} exceeded {MAX_GRAPHQL_PAGES} GraphQL pages")
    return [hydrate_pr_connections(repo, pr) for pr in prs]


def fetch_single_pr(repo: str, number: int) -> dict[str, Any]:
    owner, name = repo.split("/", 1)
    data = run_graphql(
        SINGLE_PR_GRAPHQL,
        {"owner": owner, "repo": name, "number": number},
    )
    pr = data["repository"]["pullRequest"]
    if not pr:
        raise CommandError(f"PR #{number} not found in {repo}")
    return hydrate_pr_connections(repo, pr)


def fetch_branch_rules_state(repo: str, base_ref: str) -> tuple[list[dict[str, Any]] | None, bool | None]:
    """Fetch effective branch rulesets and classic branch protection state (fail-closed on errors)."""
    encoded_base = quote(base_ref, safe="")
    try:
        raw_rules = run_gh(
            [
                "api",
                "--hostname",
                "github.com",
                "--paginate",
                "--slurp",
                f"repos/{repo}/rules/branches/{encoded_base}?per_page=100",
            ]
        )
        pages = json.loads(raw_rules)
        rules: list[dict[str, Any]] = []
        if isinstance(pages, list):
            for page in pages:
                if isinstance(page, list):
                    rules.extend(r for r in page if isinstance(r, dict))
                elif isinstance(page, dict):
                    rules.append(page)
    except CommandError:
        rules = None

    gh = find_gh_binary()
    proc = subprocess.run(
        [gh, "api", "--hostname", "github.com", f"repos/{repo}/branches/{encoded_base}/protection"],
        capture_output=True,
        text=True,
        timeout=90,
    )
    if proc.returncode == 0:
        classic_protection: bool | None = True
    else:
        combined = f"{proc.stdout}\n{proc.stderr}".lower()
        if "rate limit" in combined or "secondary rate limit" in combined or "http 429" in combined:
            raise RateLimitError((proc.stderr or proc.stdout or "").strip())
        if "http 404" in combined and "branch not protected" in combined:
            classic_protection = False
        else:
            classic_protection = None

    return rules, classic_protection


def fetch_action_required_runs(repo: str) -> dict[str, list[dict[str, Any]]]:
    """Return map head_sha -> list of action_required workflow runs (paginated)."""
    raw = run_gh(
        [
            "api",
            "--hostname",
            "github.com",
            "--paginate",
            "--slurp",
            f"repos/{repo}/actions/runs?status=action_required&per_page=100",
        ]
    )
    pages = json.loads(raw)
    by_sha: dict[str, list[dict[str, Any]]] = {}
    page_list = pages if isinstance(pages, list) else [pages]
    for page in page_list:
        if not isinstance(page, dict):
            continue
        for run in page.get("workflow_runs") or []:
            sha = str(run.get("head_sha") or "").lower()
            if not sha:
                continue
            by_sha.setdefault(sha, []).append(
                {
                    "id": run["id"],
                    "name": run.get("name") or "",
                    "created_at": run.get("created_at") or "",
                    "head_sha": sha,
                }
            )
    return by_sha


def fetch_commit_changed_files(
    repo: str,
    *,
    base_sha: str,
    head_sha: str,
    expected_count: int | None = None,
) -> tuple[list[str], bool]:
    """Fetch changed file paths strictly bound to immutable base_sha...head_sha (including previous_filename)."""
    if not base_sha or not head_sha:
        return [], True
    raw = run_gh(
        [
            "api",
            "--hostname",
            "github.com",
            f"repos/{repo}/compare/{quote(base_sha, safe='')}...{quote(head_sha, safe='')}",
        ]
    )
    entries, truncated = parse_compare_files(raw, expected_count=expected_count)
    return extract_changed_paths(entries), truncated


def fetch_commit_changed_entries(
    repo: str, *, base_sha: str, head_sha: str, expected_count: int | None = None,
) -> tuple[list[dict[str, Any]], bool]:
    """Like fetch_commit_changed_files, but keep each file's status and patch."""
    if not base_sha or not head_sha:
        return [], True
    raw = run_gh(["api", "--hostname", "github.com",
                  f"repos/{repo}/compare/{quote(base_sha, safe='')}...{quote(head_sha, safe='')}"])
    return parse_compare_files(raw, expected_count=expected_count)


def parse_compare_files(raw: str, *, expected_count: int | None) -> tuple[list[dict[str, Any]], bool]:
    parsed = json.loads(raw)
    if not isinstance(parsed, dict):
        return [], True
    status = str(parsed.get("status") or "").lower()
    files = parsed.get("files")
    if status not in ("ahead", "diverged", "identical") or not isinstance(files, list):
        return [], True
    entries = [item for item in files if isinstance(item, dict)]
    truncated = (
        len(entries) != len(files)
        or len(entries) >= COMPARE_FILES_LIMIT
        or (expected_count is not None and len(entries) != expected_count)
        or any(not str(item.get("filename") or "").strip() or (
            item.get("status") == "renamed" and not str(item.get("previous_filename") or "").strip()
        ) for item in entries)
    )
    return entries, truncated


def fetch_base_behind_by(repo: str, *, base_sha: str, head_sha: str) -> int | None:
    """Return commits head_sha is behind base_sha (0 means base_sha is an ancestor of head_sha)."""
    if not base_sha or not head_sha:
        return None
    try:
        raw = run_gh(
            [
                "api",
                "--hostname",
                "github.com",
                f"repos/{repo}/compare/{quote(base_sha, safe='')}...{quote(head_sha, safe='')}",
            ]
        )
        parsed = json.loads(raw)
    except (CommandError, json.JSONDecodeError):
        return None
    if not isinstance(parsed, dict):
        return None
    status = str(parsed.get("status") or "").lower()
    behind_by = parsed.get("behind_by")
    if status not in ("ahead", "identical", "behind", "diverged") or not isinstance(behind_by, int):
        return None
    return behind_by


def cmd_scan(args: argparse.Namespace) -> int:
    config = load_local_config(args.config)
    skip_authors = {a.lower() for a in config.get("skip_authors", [])}
    trusted_fork_authors = set(config.get("trusted_fork_authors", []))
    raw_aliases = config.get("author_aliases", {})
    if not isinstance(raw_aliases, dict):
        raise ValueError("config field 'author_aliases' must be a JSON object")
    author_aliases = {str(k): str(v) for k, v in raw_aliases.items()}
    external_pr_policy = normalize_external_pr_policy(config.get("external_pr_policy"))
    reviewer = configured_reviewer(config, args.reviewer)

    skip_authors.add(reviewer.lower())
    open_prs = fetch_open_prs(args.repo)
    maintainers = fetch_maintainers(args.repo) if open_prs else set()
    now = datetime.now(timezone.utc)
    candidates = [
        pr
        for pr in open_prs
        if ((pr.get("author") or {}).get("login") or "").lower() not in skip_authors
        or author_decision_at(pr, maintainers, reviewer, now)
    ]

    action_req_by_sha = fetch_action_required_runs(args.repo) if candidates else {}
    rules_cache: dict[str, tuple[list[dict[str, Any]] | None, bool | None]] = {}

    evaluated: list[dict[str, Any]] = []
    for pr in candidates:
        base_ref = str(pr.get("baseRefName") or "")
        if base_ref and base_ref not in rules_cache:
            rules_cache[base_ref] = fetch_branch_rules_state(args.repo, base_ref)
        branch_rules, classic_protection = rules_cache.get(base_ref, (None, None))

        head_sha = str(pr.get("headRefOid") or "").lower()
        base_sha = str(
            pr.get("baseRefOid") or ((pr.get("baseRef") or {}).get("target") or {}).get("oid") or ""
        ).strip()
        base_tip = str(((pr.get("baseRef") or {}).get("target") or {}).get("oid") or "").strip()

        req_runs = action_req_by_sha.get(head_sha, [])
        changed_files: list[str] = []
        files_truncated = False
        if req_runs:
            expected_files = pr.get("changedFiles")
            try:
                changed_files, files_truncated = fetch_commit_changed_files(
                    args.repo,
                    base_sha=base_sha,
                    head_sha=head_sha,
                    expected_count=int(expected_files) if isinstance(expected_files, int) else None,
                )
            except (CommandError, json.JSONDecodeError):
                changed_files, files_truncated = [], True

        base_behind_by: int | None = None
        if rules_require_strict_status_checks(branch_rules) and base_tip and head_sha:
            base_behind_by = fetch_base_behind_by(args.repo, base_sha=base_tip, head_sha=head_sha)

        evaluated.append(
            evaluate_pr(
                pr,
                action_required_runs=req_runs,
                changed_files=changed_files,
                files_truncated=files_truncated,
                trusted_fork_authors=trusted_fork_authors,
                author_aliases=author_aliases,
                external_pr_policy=external_pr_policy,
                branch_rules=branch_rules,
                classic_branch_protection=classic_protection,
                base_behind_by=base_behind_by,
                reviewer=reviewer,
                maintainers=maintainers,
                delegated=delegation_active(config, reviewer, maintainers),
            )
        )

    evaluated.sort(key=lambda item: item["number"])
    report = {
        "repo": args.repo,
        "reviewer": reviewer,
        "scanned_at": datetime.now(timezone.utc).isoformat(),
        "open_count": len(evaluated),
        "actionable_count": sum(1 for item in evaluated if item["needs_agent"]),
        "external_action_count": sum(1 for item in evaluated if item.get("needs_external_action")),
        "prs": evaluated,
    }
    text = json.dumps(report, ensure_ascii=False, indent=2) + "\n"
    if args.output:
        out_path = Path(args.output)
        out_path.parent.mkdir(parents=True, exist_ok=True)
        tmp = out_path.with_suffix(out_path.suffix + f".tmp.{os.getpid()}")
        tmp.write_text(text, encoding="utf-8")
        tmp.replace(out_path)
    else:
        sys.stdout.write(text)
    return 0


def ensure_labels_exist(
    repo: str,
    target_names: set[str] | frozenset[str] | None = None,
) -> list[str]:
    raw = run_gh(
        [
            "api",
            "--hostname",
            "github.com",
            "--paginate",
            f"repos/{repo}/labels?per_page=100",
            "--jq",
            ".[].name",
        ]
    )
    existing = {line.strip().lower() for line in raw.splitlines() if line.strip()}
    wanted_lower = {n.lower() for n in target_names} if target_names is not None else None
    created: list[str] = []
    for name, color, description in MANAGED_LABELS:
        if wanted_lower is not None and name.lower() not in wanted_lower:
            continue
        if name.lower() in existing:
            continue
        run_gh(
            [
                "api",
                "--hostname",
                "github.com",
                "-X",
                "POST",
                f"repos/{repo}/labels",
                "-f",
                f"name={name}",
                "-f",
                f"color={color}",
                "-f",
                f"description={description}",
            ]
        )
        created.append(name)
    return created


def cmd_ensure_labels(args: argparse.Namespace) -> int:
    created = ensure_labels_exist(args.repo)
    print(json.dumps({"ok": True, "created": created}, ensure_ascii=False))
    return 0


def canonical_review_labels(kind: str, verdict: str) -> set[str]:
    if kind not in ("bug", "aligned", "product"):
        raise ValueError(f"unsupported kind: {kind}")
    if verdict not in ("pass", "changes_requested", "needs_maintainer"):
        raise ValueError(f"unsupported verdict: {verdict}")
    labels = {f"review:{kind}"}
    if verdict == "pass":
        labels.add("review:approved")
    elif verdict == "needs_maintainer":
        labels.add("review:needs-maintainer")
    elif verdict == "changes_requested":
        labels.add("review:changes-requested")
    return labels


def build_review_body_with_marker(
    raw_body: str,
    *,
    head_sha: str,
    base_ref: str,
    kind: str,
    verdict: str,
    delegated: bool = False,
) -> str:
    """Normalize review body and append a verified single-line xdial-review marker."""
    cleaned = raw_body.replace("\r\n", "\n").replace("\r", "\n").strip()
    if "xdial-maintainer-decision" in cleaned:
        raise ValueError("only an administrator author may submit their own decision on GitHub")
    if not cleaned:
        raise ValueError("review body must not be empty")
    if "\n" not in cleaned and "\\n" in cleaned:
        raise ValueError(
            "review body contains literal '\\n' with no real newlines; pass real newlines or use --body-file"
        )
    lines = cleaned.splitlines()
    while lines and not lines[-1].strip():
        lines.pop()
    while lines and (
        MARKER_RE.match(lines[-1].strip())
        or lines[-1].strip().startswith("<!-- xdial-review ")
    ):
        lines.pop()
        while lines and not lines[-1].strip():
            lines.pop()
    if not lines:
        raise ValueError("review body must include human-readable review text before the marker")
    if verdict == "needs_dash":
        raise ValueError("legacy verdict is read-only")
    suffix = " decision=delegated" if delegated else ""
    marker_line = f"<!-- xdial-review head={head_sha.lower()} base={base_ref} kind={kind} verdict={verdict}{suffix} -->"
    if not MARKER_RE.match(marker_line):
        raise ValueError(f"assembled marker failed validation: {marker_line}")
    return "\n".join(lines) + "\n\n" + marker_line


def sync_pr_labels(
    repo: str,
    pr_number: int,
    *,
    current_labels: set[str],
    add_labels: set[str],
    remove_labels: set[str],
    dry_run: bool = False,
) -> dict[str, list[str]]:
    current_lower = {lbl.lower(): lbl for lbl in current_labels}
    to_add = sorted(lbl for lbl in add_labels if lbl.lower() not in current_lower)
    to_remove = sorted(
        current_lower[lbl.lower()]
        for lbl in remove_labels
        if lbl.lower() in current_lower and lbl.lower() not in {a.lower() for a in add_labels}
    )
    if not dry_run:
        if to_add:
            ensure_labels_exist(repo, set(to_add))
            run_gh(
                [
                    "api",
                    "--hostname",
                    "github.com",
                    "-X",
                    "POST",
                    f"repos/{repo}/issues/{pr_number}/labels",
                    "--input",
                    "-",
                ],
                stdin_text=json.dumps({"labels": to_add}, ensure_ascii=False),
            )
        for lbl in to_remove:
            run_gh(
                [
                    "api",
                    "--hostname",
                    "github.com",
                    "-X",
                    "DELETE",
                    f"repos/{repo}/issues/{pr_number}/labels/{quote(lbl, safe='')}",
                ]
            )
    return {"added": to_add, "removed": to_remove}


# Only this workflow may use the ordinary bug/aligned path, subject to the
# full-text comparison below. Other workflows need a product decision.
REVIEWABLE_WORKFLOW = ".github/workflows/ci.yml"


def is_workflow_file(path: str) -> bool:
    """Match a workflow directly under the canonical directory, never a local action."""
    return re.fullmatch(r"\.github/workflows/[^/\\\r\n]+\.ya?ml", path) is not None


def is_plain_run_step(lines: list[str]) -> bool:
    """A step holding only name, run and timeout-minutes, with no expressions."""
    if any("${{" in line for line in lines):
        return False
    keys: set[str] = set()
    in_block = False
    for line in [" " * 8 + lines[0][8:], *lines[1:]]:
        if in_block and (not line.strip() or line.startswith(" " * 10)):
            continue
        in_block = False
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        match = re.fullmatch(r" {8}(name|run|timeout-minutes): +(\S.*)", line.rstrip())
        if not match or match[1] in keys:
            return False
        keys.add(match[1])
        if match[1] == "run" and re.fullmatch(r"[|>][+-]?", match[2]):
            in_block = True
        # Anchors, tags, flow collections and quoted scalars can reach past this step.
        elif match[2][0] in "&*!{[|>\"'":
            return False
    return "run" in keys


def workflow_skeleton(text: str) -> list[str] | None:
    """Everything in the main workflow that ordinary bug/aligned review may not change.

    Unrecognized layouts stay in the skeleton, so they can only veto.
    """
    if any(char in text for char in "\x85\u2028\u2029"):
        return None
    lines = text.split("\n")
    kept: list[str] = []
    in_jobs = in_steps = False
    index = 0
    while index < len(lines):
        line = lines[index]
        end = index + 1
        meaningful = bool(line.strip()) and not line.lstrip().startswith("#")
        if in_steps and line.startswith("      - "):
            while end < len(lines) and (not lines[end].strip() or lines[end].startswith(" " * 8)
                                        or lines[end].lstrip().startswith("#")):
                end += 1
            if not is_plain_run_step(lines[index:end]):
                kept.extend(item for item in lines[index:end]
                            if item.strip() and not item.lstrip().startswith("#"))
        elif meaningful:
            if not line.startswith(" "):
                in_jobs = line.rstrip() == "jobs:"
            in_steps = (in_jobs and line.rstrip() == "    steps:") or (in_steps and line.startswith(" " * 5))
            if in_jobs:
                line = re.sub(r"^(    timeout-minutes:) +\d+ *$", r"\1 N", line)
            kept.append(line)
        index = end
    return kept


def fetch_workflow_text(repo: str, sha: str) -> str:
    return run_gh(["api", "--hostname", "github.com", "-H", "Accept: application/vnd.github.raw+json",
                   f"repos/{repo}/contents/{REVIEWABLE_WORKFLOW}?ref={quote(sha, safe='')}"])


def check_workflow_change(repo: str, *, base_sha: str, head_sha: str, paths: list[str]) -> None:
    """Compare the CI workflow at the merge base and the head; patches lack parent keys."""
    raw = run_gh(["api", "--hostname", "github.com",
                  f"repos/{repo}/compare/{quote(base_sha, safe='')}...{quote(head_sha, safe='')}"])
    entries, truncated = parse_compare_files(raw, expected_count=None)
    workflow = [entry for entry in entries
                if REVIEWABLE_WORKFLOW in (entry.get("filename"), entry.get("previous_filename"))]
    merge_base = str((json.loads(raw).get("merge_base_commit") or {}).get("sha") or "")
    if (truncated or extract_changed_paths(entries) != paths or len(workflow) != 1
            or workflow[0].get("status") != "modified" or not merge_base):
        raise CommandError("CI workflow change cannot be verified")
    before = workflow_skeleton(fetch_workflow_text(repo, merge_base))
    after = workflow_skeleton(fetch_workflow_text(repo, head_sha))
    if before is None or before != after:
        raise CommandError("CI workflow changes more than plain run steps and job timeouts")


def normalize_path(path: str) -> str:
    path = path.strip().replace("\\", "/").lower()
    while path.startswith("./"):
        path = path[2:]
    return path.lstrip("/")


def reserved_for_admin(path: str) -> bool:
    """Paths no delegation covers: the review rules themselves, credentials and release gates."""
    if is_workflow_file(path):
        return False
    path = normalize_path(path)
    return (
        not path
        or path.startswith((".github/", ".cindy/", "docs/agent/pr-review", "scripts/pr-review/",
                            "scripts/tests/test_pr_review", "scripts/publish-release", "scripts/release-",
                            "scripts/verify-release", "scripts/check-public-content",
                            "scripts/verify-macos-identity",
                            # Checks release.yml, publish-release.py and release-contract.sh gate a release on.
                            "scripts/check-beta-shared-formats", "scripts/verify-macos-component-names",
                            "scripts/verify-macos-deployment-target", "scripts/windows_preview.py"))
        or path.rsplit("/", 1)[-1] in {"agents.md", "claude.md", "product-principles.md", "security.md",
                                       "exportoptions.plist"}
        or path.endswith((".entitlements", ".mobileprovision"))
    )


def requires_manual_review(path: str) -> bool:
    # A path can veto automatic approval, never establish that the diff is safe.
    # Only governance, workflow, signing/privilege and release surfaces veto here.
    # Core networking, dependency patches and build/test scripts are reviewed on
    # their actual behavior and may merge automatically. The main CI workflow is
    # checked by check_workflow_change instead, by exact path only.
    if path == REVIEWABLE_WORKFLOW:
        return False
    normalized = normalize_path(path)
    return (
        reserved_for_admin(path)
        or normalized.startswith((".github/", "docs/agent/", "packaging/"))
        or normalized.rsplit("/", 1)[-1] in {"architecture.md", "androidmanifest.xml", "project.yml", "store.yml"}
        or normalized.endswith((".manifest", ".xcconfig", ".pbxproj"))
    )


def check_auto_review_scope(repo: str, pr: dict[str, Any], *, delegated: bool = False) -> None:
    count = pr.get("changedFiles")
    if pr.get("baseRefName") != "main" or not isinstance(count, int) or count < 1:
        raise CommandError("automatic approval requires main and a complete changed file list")
    entries, truncated = fetch_commit_changed_entries(
        repo, base_sha=pr.get("baseRefOid") or "", head_sha=pr["headRefOid"], expected_count=count,
    )
    paths = extract_changed_paths(entries)
    vetoed = reserved_for_admin if delegated else requires_manual_review
    if truncated or not paths or any(vetoed(path) for path in paths):
        raise CommandError("sensitive or incomplete changes require maintainer review")
    if not delegated and REVIEWABLE_WORKFLOW in paths:
        check_workflow_change(repo, base_sha=pr.get("baseRefOid") or "", head_sha=pr["headRefOid"], paths=paths)


def live_branch_checks(repo: str, pr: dict[str, Any]) -> dict[str, Any]:
    """Give approval retries and merge the same branch protection evidence."""
    base_ref = pr.get("baseRefName")
    rules, classic = fetch_branch_rules_state(repo, base_ref) if base_ref else (None, None)
    base_tip = ((pr.get("baseRef") or {}).get("target") or {}).get("oid")
    behind = None
    if rules_require_strict_status_checks(rules) and base_tip and pr.get("headRefOid"):
        behind = fetch_base_behind_by(repo, base_sha=base_tip, head_sha=pr["headRefOid"])
    return {"branch_rules": rules, "classic_branch_protection": classic, "base_behind_by": behind}


def cmd_post_review(args: argparse.Namespace) -> int:
    event = str(args.event).upper()
    kind = str(args.kind).lower()
    verdict = str(args.verdict).lower()

    if event == "APPROVE" and verdict != "pass":
        raise CommandError(f"event=APPROVE requires verdict=pass, got {verdict}")
    if event == "REQUEST_CHANGES" and verdict != "changes_requested":
        raise CommandError(f"event=REQUEST_CHANGES requires verdict=changes_requested, got {verdict}")
    if event == "COMMENT" and verdict == "pass":
        raise CommandError("event=COMMENT cannot use verdict=pass; use event=APPROVE instead")
    delegated = bool(args.delegated_decision)
    if delegated and (kind != "product" or event != "APPROVE" or args.maintainer_confirmed):
        raise CommandError("--delegated-decision only applies to approving a product PR on its own")
    if kind == "product" and (verdict == "pass" or event == "APPROVE") and not (args.maintainer_confirmed or delegated):
        raise CommandError(
            "refusing to approve/pass a product PR without --maintainer-confirmed or --delegated-decision"
        )

    if args.body_file:
        raw_body = (
            sys.stdin.read()
            if args.body_file == "-"
            else Path(args.body_file).read_text(encoding="utf-8")
        )
    else:
        raw_body = str(args.body or "")

    pr = fetch_single_pr(args.repo, args.pr_number)
    live_sha = str(pr.get("headRefOid") or "").lower()
    if live_sha != args.head_sha.lower():
        raise CommandError(
            f"head SHA mismatch for PR #{args.pr_number}: expected {args.head_sha}, live is {live_sha}"
        )
    if str(pr.get("state") or "").upper() != "OPEN":
        raise CommandError(f"PR #{args.pr_number} is not OPEN; refusing to post review")

    base_ref = str(pr.get("baseRefName") or "")
    if not base_ref:
        raise CommandError(f"PR #{args.pr_number} missing baseRefName")

    if event == "APPROVE":
        config = load_local_config(args.config)
        reviewer = configured_reviewer(config, args.reviewer)
        author = ((pr.get("author") or {}).get("login") or "").lower()
        if not author or author == reviewer.lower():
            raise CommandError("refusing self-approval or approval of an unknown author")
        escalation = parse_review_marker(
            (pr.get("reviews") or {}).get("nodes") or [], head_sha=live_sha,
            base_ref=base_ref, reviewer=reviewer, escalation_only=True,
        )
        maintainers = fetch_maintainers(args.repo)
        decision = maintainer_decision(
            pr, maintainers=maintainers, reviewer=reviewer, require_manual=True,
        )
        if decision.incomplete or decision.changes_requested_at:
            raise CommandError("incomplete maintainer data or active CHANGES_REQUESTED on current head")
        if kind == "aligned" and not verified_colleague(pr):
            raise CommandError("aligned approval requires a verified organization member")
        if delegated:
            if not delegation_active(config, reviewer, maintainers):
                raise CommandError("delegated decisions are not enabled by a current repository admin")
            if not verified_colleague(pr):
                raise CommandError("delegated approval requires a verified organization member")
        elif (kind == "product" or escalation) and not decision.approved:
            raise CommandError("missing explicit repository admin approval on current head")

        if delegated or (kind in ("bug", "aligned") and not escalation):
            # Re-evaluate after the read-only review. A clean dispatch snapshot may be stale.
            branch_checks = {}
            if pr.get("isCrossRepository") and pr.get("mergeStateStatus") == "BLOCKED":
                branch_checks = live_branch_checks(args.repo, pr)
            live = evaluate_pr(
                pr, reviewer=reviewer, maintainers=maintainers, **branch_checks,
                delegated=delegation_active(config, reviewer, maintainers),
                trusted_fork_authors=set(config.get("trusted_fork_authors", [])),
                external_pr_policy=config.get("external_pr_policy", DEFAULT_EXTERNAL_PR_POLICY),
            )
            # A delegated decision may also settle a PR that was already handed off.
            allowed = {"needs_review", "ready_to_merge"} | ({"needs_maintainer"} if delegated else set())
            if (live["truncated_fields"] or live["mergeable"] != "MERGEABLE" or live["action"] not in allowed
                    or live["unresolved_threads"] or not live["checks"]["all_required_green"]):
                raise CommandError(f"automatic approval blocked: {live['action']}")
            check_auto_review_scope(args.repo, pr, delegated=delegated)

    final_body = build_review_body_with_marker(
        raw_body,
        head_sha=live_sha,
        base_ref=base_ref,
        kind=kind,
        verdict=verdict,
        delegated=delegated,
    )

    review_id: int | None = None
    html_url: str | None = None
    already_submitted = False
    if not args.dry_run:
        expected_state = {
            "APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED",
        }[event]
        latest_review = next(
            (
                review for review in reversed((pr.get("reviews") or {}).get("nodes") or [])
                if review.get("viewerDidAuthor") and review.get("submittedAt")
            ),
            {},
        )
        if (
            latest_review.get("state") == expected_state
            and (latest_review.get("commit") or {}).get("oid") == live_sha
            and str(latest_review.get("body") or "").replace("\r\n", "\n").strip() == final_body
        ):
            already_submitted = True
            if latest_review.get("fullDatabaseId") is not None:
                review_id = int(latest_review["fullDatabaseId"])
            html_url = latest_review.get("url")

    if not args.dry_run and not already_submitted:
        payload = {
            "commit_id": live_sha,
            "event": event,
            "body": final_body,
        }
        raw_resp = run_gh(
            [
                "api",
                "--hostname",
                "github.com",
                "-X",
                "POST",
                f"repos/{args.repo}/pulls/{args.pr_number}/reviews",
                "--input",
                "-",
            ],
            stdin_text=json.dumps(payload, ensure_ascii=False),
        )
        parsed = json.loads(raw_resp) if raw_resp.strip() else {}
        review_id = parsed.get("id")
        html_url = parsed.get("html_url")

    labels_result: dict[str, list[str]] | None = None
    if args.sync_labels:
        current_labels = {
            str(n["name"]) for n in ((pr.get("labels") or {}).get("nodes") or []) if n.get("name")
        }
        desired = canonical_review_labels(kind, verdict)
        labels_result = sync_pr_labels(
            args.repo,
            args.pr_number,
            current_labels=current_labels,
            add_labels=desired,
            remove_labels=MANAGED_REVIEW_LABEL_NAMES - desired,
            dry_run=args.dry_run,
        )

    print(
        json.dumps(
            {
                "ok": True,
                "pr": args.pr_number,
                "head_sha": live_sha,
                "base_ref": base_ref,
                "event": event,
                "kind": kind,
                "verdict": verdict,
                "review_id": review_id,
                "html_url": html_url,
                "labels": labels_result,
                "dry_run": args.dry_run,
            },
            ensure_ascii=False,
        )
    )
    return 0


def build_external_pr_notice(mode: str) -> str:
    action_zh = (
        "此 PR 将按仓库政策关闭，不会由审核流程放行 CI。"
        if mode == "close"
        else "已为此 PR 挂上 `review:external` 与 `on-hold` 标签，暂不触发 CI 或自动审核。"
    )
    return (
        "感谢关注 XDial。本仓库是心动公司完全内部使用的工具，仅限公司内部研发与使用，"
        "不对外提供支持，也不接受外部功能 PR；如有定制或二次开发需求，欢迎按 MIT 协议自行 fork 维护。\n\n"
        "如果您是公司内部同事，请使用已加入 `xindong` 组织的公司 GitHub 账号重新提交"
        "（推荐直接在本仓库开分支），或联系维护者将账号加入信任名单。\n\n"
        f"{action_zh}\n\n"
        "Thanks for your interest in XDial. This repository is maintained strictly for internal use at XD "
        "and does not accept external PRs. You are welcome to maintain your own modifications in a fork "
        "under the MIT License.\n\n"
        f"{EXTERNAL_NOTICE_MARKER}"
    )


def cmd_handle_external(args: argparse.Namespace) -> int:
    config = load_local_config(args.config)
    trusted_fork_authors = {a.lower() for a in config.get("trusted_fork_authors", [])}
    reviewer = configured_reviewer(config, args.reviewer)
    mode = normalize_external_pr_policy(args.mode or config.get("external_pr_policy"))
    if mode == "review":
        raise CommandError("external_pr_policy=review does not perform automatic external PR handling")

    pr = fetch_single_pr(args.repo, args.pr_number)
    live_sha = str(pr.get("headRefOid") or "").lower()
    if live_sha != args.head_sha.lower():
        raise CommandError(
            f"head SHA mismatch for PR #{args.pr_number}: expected {args.head_sha}, live is {live_sha}"
        )
    if str(pr.get("state") or "").upper() != "OPEN" or pr.get("isDraft"):
        raise CommandError(f"PR #{args.pr_number} is closed or draft; refusing external PR action")

    from_fork = bool(pr.get("isCrossRepository"))
    author = ((pr.get("author") or {}).get("login") or "").strip()
    assoc = str(pr.get("authorAssociation") or "").upper()
    if not from_fork or assoc in INTERNAL_ASSOCIATIONS or author.lower() in trusted_fork_authors:
        raise CommandError(
            f"PR #{args.pr_number} by {author} (fork={from_fork}, association={assoc}) is internal/trusted; refusing"
        )

    base_ref = str(pr.get("baseRefName") or "")
    reviews = (pr.get("reviews") or {}).get("nodes") or []
    marker = parse_review_marker(reviews, head_sha=live_sha, base_ref=base_ref, reviewer=reviewer)
    decision = maintainer_decision(pr, maintainers=fetch_maintainers(args.repo), reviewer=reviewer)
    if marker is not None or decision.approved or decision.changes_requested_at or decision.incomplete:
        raise CommandError(f"PR #{args.pr_number} already has reviewer activity on current head; refusing")

    current_labels = {
        str(n["name"]) for n in ((pr.get("labels") or {}).get("nodes") or []) if n.get("name")
    }
    labels_lower = {lbl.lower() for lbl in current_labels}
    if external_policy_already_handled(mode, labels_lower):
        print(
            json.dumps(
                {
                    "ok": True,
                    "pr": args.pr_number,
                    "head_sha": live_sha,
                    "mode": mode,
                    "skipped": True,
                    "reason": "already labeled external or on-hold",
                },
                ensure_ascii=False,
            )
        )
        return 0

    existing_comments = (pr.get("comments") or {}).get("nodes") or []
    already_commented = any(
        EXTERNAL_NOTICE_MARKER in str(c.get("body") or "")
        for c in existing_comments
    )
    commented = False
    if not already_commented:
        if not args.dry_run:
            run_gh(
                [
                    "api",
                    "--hostname",
                    "github.com",
                    "-X",
                    "POST",
                    f"repos/{args.repo}/issues/{args.pr_number}/comments",
                    "--input",
                    "-",
                ],
                stdin_text=json.dumps({"body": build_external_pr_notice(mode)}, ensure_ascii=False),
            )
        commented = True

    add_labels = {"review:external", "on-hold"} if mode == "hold" else {"review:external"}
    labels_result = sync_pr_labels(
        args.repo,
        args.pr_number,
        current_labels=current_labels,
        add_labels=add_labels,
        remove_labels=set(),
        dry_run=args.dry_run,
    )

    closed = False
    if mode == "close":
        if not args.dry_run:
            run_gh(
                [
                    "api",
                    "--hostname",
                    "github.com",
                    "-X",
                    "PATCH",
                    f"repos/{args.repo}/pulls/{args.pr_number}",
                    "--input",
                    "-",
                ],
                stdin_text=json.dumps({"state": "closed"}, ensure_ascii=False),
            )
        closed = True

    print(
        json.dumps(
            {
                "ok": True,
                "pr": args.pr_number,
                "head_sha": live_sha,
                "mode": mode,
                "commented": commented,
                "labels": labels_result,
                "closed": closed,
                "dry_run": args.dry_run,
            },
            ensure_ascii=False,
        )
    )
    return 0


def cmd_approve_fork_ci(args: argparse.Namespace) -> int:
    config = load_local_config(args.config)
    trusted_fork_authors = set(config.get("trusted_fork_authors", []))
    pr = fetch_single_pr(args.repo, args.pr_number)
    live_sha = str(pr.get("headRefOid") or "").lower()
    if live_sha != args.head_sha.lower():
        raise CommandError(
            f"head SHA mismatch for PR #{args.pr_number}: expected {args.head_sha}, live is {live_sha}"
        )
    if str(pr.get("state") or "").upper() != "OPEN" or pr.get("isDraft"):
        raise CommandError(f"PR #{args.pr_number} is closed or draft; refusing CI approval")

    base_sha = str(
        pr.get("baseRefOid") or ((pr.get("baseRef") or {}).get("target") or {}).get("oid") or ""
    ).strip()
    expected_files = pr.get("changedFiles")
    changed_files, files_truncated = fetch_commit_changed_files(
        args.repo,
        base_sha=base_sha,
        head_sha=live_sha,
        expected_count=int(expected_files) if isinstance(expected_files, int) else None,
    )
    author = ((pr.get("author") or {}).get("login") or "").strip()
    safe, reasons = classify_fork_ci_safety(
        author=author,
        author_association=str(pr.get("authorAssociation") or ""),
        changed_files=changed_files,
        trusted_fork_authors=trusted_fork_authors,
        files_truncated=files_truncated,
    )

    def require_live_approval(snapshot: dict[str, Any]) -> None:
        if args.delegated_decision:
            maintainers = fetch_maintainers(args.repo)
            reviewer = configured_reviewer(config, args.reviewer)
            decision = maintainer_decision(snapshot, maintainers=maintainers, reviewer=reviewer)
            outside = (not delegation_active(config, reviewer, maintainers) or not verified_colleague(snapshot)
                       or decision.incomplete or decision.changes_requested_at
                       or files_truncated or not changed_files
                       # Deciding whether to merge a workflow does not authorize running it on a fork.
                       or any(is_workflow_file(path) or reserved_for_admin(path) for path in changed_files))
            if not outside:
                try:
                    # Same target branch, reserved path and workflow checks as the approval itself.
                    check_auto_review_scope(args.repo, snapshot, delegated=True)
                except CommandError:
                    outside = True
            if outside:
                raise CommandError("sensitive CI is outside the delegated scope; an admin must approve it")
            return
        decision = maintainer_decision(
            snapshot, maintainers=fetch_maintainers(args.repo),
            reviewer=configured_reviewer(config, args.reviewer), require_manual=True,
        )
        if not decision.approved:
            raise CommandError("sensitive CI requires explicit repository admin approval on current head")

    if not safe and not (args.force_maintainer_approved or args.delegated_decision):
        raise CommandError(
            f"refusing automatic fork CI approval for PR #{args.pr_number}: {'; '.join(reasons)}"
        )

    if not safe:
        require_live_approval(pr)

    # The head can stay unchanged while an admin leaves or a review is withdrawn.
    pr_recheck = fetch_single_pr(args.repo, args.pr_number)
    recheck_sha = str(pr_recheck.get("headRefOid") or "").lower()
    if recheck_sha != live_sha:
        raise CommandError(
            f"PR #{args.pr_number} head changed during validation: validated {live_sha}, live is {recheck_sha}"
        )
    if str(pr_recheck.get("state") or "").upper() != "OPEN" or pr_recheck.get("isDraft"):
        raise CommandError(f"PR #{args.pr_number} became closed or draft during validation; refusing CI approval")

    if not safe:
        require_live_approval(pr_recheck)

    runs = [
        r
        for r in fetch_action_required_runs(args.repo).get(live_sha, [])
        if str(r.get("name") or "") != "Claude PR Review"
        and str(r.get("head_sha") or "").lower() == live_sha
    ]
    approved_ids: list[int] = []
    for run in runs:
        run_id = int(run["id"])
        if not args.dry_run:
            run_gh(
                [
                    "api",
                    "--hostname",
                    "github.com",
                    "-X",
                    "POST",
                    f"repos/{args.repo}/actions/runs/{run_id}/approve",
                ]
            )
        approved_ids.append(run_id)
    print(
        json.dumps(
            {
                "ok": True,
                "pr": args.pr_number,
                "head_sha": live_sha,
                "dry_run": args.dry_run,
                "approved_run_ids": approved_ids,
            },
            ensure_ascii=False,
        )
    )
    return 0


def cmd_merge(args: argparse.Namespace) -> int:
    config = load_local_config(args.config)
    reviewer = configured_reviewer(config, args.reviewer)
    pr = fetch_single_pr(args.repo, args.pr_number)
    live_sha = str(pr.get("headRefOid") or "").lower()
    if live_sha != args.head_sha.lower():
        raise CommandError(
            f"head SHA mismatch for PR #{args.pr_number}: expected {args.head_sha}, live is {live_sha}"
        )

    base_ref = str(pr.get("baseRefName") or "")
    maintainers = fetch_maintainers(args.repo)
    evaluated = evaluate_pr(
        pr, maintainers=maintainers, reviewer=reviewer,
        delegated=delegation_active(config, reviewer, maintainers),
        **live_branch_checks(args.repo, pr),
    )
    elig = evaluated["merge_eligibility"]
    if not elig["eligible"]:
        raise CommandError(
            f"PR #{args.pr_number} is NOT eligible to merge: {'; '.join(elig['blockers'])}"
        )

    if (evaluated["marker"] or {}).get("delegated"):
        if not evaluated["verified_colleague"]:
            raise CommandError("delegated approval requires a verified organization member")
        check_auto_review_scope(args.repo, pr, delegated=True)
    elif (evaluated["marker"] or {}).get("kind") in ("bug", "aligned") and not evaluated["author_decision_at"]:
        # An earlier hand-off always requires a separate approval, already checked above.
        if not parse_review_marker(
            (pr.get("reviews") or {}).get("nodes") or [], head_sha=live_sha,
            base_ref=base_ref, reviewer=reviewer, escalation_only=True,
        ):
            check_auto_review_scope(args.repo, pr)

    merge_mode = elig["merge_mode"]
    merge_cmd = [
        "pr",
        "merge",
        str(args.pr_number),
        "--repo",
        args.repo,
        "--merge",
        "--match-head-commit",
        live_sha,
    ]
    if merge_mode == "admin_fork_codeql":
        merge_cmd.append("--admin")

    if not args.dry_run:
        run_gh(merge_cmd, timeout=120)

    print(
        json.dumps(
            {
                "ok": True,
                "pr": args.pr_number,
                "head_sha": live_sha,
                "merge_mode": merge_mode,
                "dry_run": args.dry_run,
            },
            ensure_ascii=False,
        )
    )
    return 0


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="xindong/XDial automated PR review helper")
    parser.add_argument("--repo", default=DEFAULT_REPO, help="GitHub owner/repo")
    parser.add_argument("--reviewer", default=None, help="Trusted reviewer GitHub login")
    parser.add_argument("--config", default=None, help="Optional local config JSON path")
    sub = parser.add_subparsers(dest="command", required=True)

    p_scan = sub.add_parser("scan", help="Scan open non-reviewer PRs and print JSON state")
    p_scan.add_argument("--output", default=None, help="Write JSON report atomically to this path")
    p_scan.set_defaults(func=cmd_scan)

    p_labels = sub.add_parser("ensure-labels", help="Create managed review:* labels if missing")
    p_labels.set_defaults(func=cmd_ensure_labels)

    p_ci = sub.add_parser("approve-fork-ci", help="Approve action_required workflow runs for a safe fork PR")
    p_ci.add_argument("pr_number", type=int)
    p_ci.add_argument("head_sha")
    p_ci.add_argument("--force-maintainer-approved", action="store_true", help="Override safety check after explicit maintainer approval")
    p_ci.add_argument("--delegated-decision", action="store_true",
                      help="Approve a colleague's CI run after reading the diff, when an admin has delegated decisions")
    p_ci.add_argument("--dry-run", action="store_true")
    p_ci.set_defaults(func=cmd_approve_fork_ci)

    p_merge = sub.add_parser("merge", help="Verify all merge gates live and merge PR")
    p_merge.add_argument("pr_number", type=int)
    p_merge.add_argument("head_sha")
    p_merge.add_argument("--dry-run", action="store_true")
    p_merge.set_defaults(func=cmd_merge)

    p_review = sub.add_parser(
        "post-review",
        help="Submit a commit-bound review with validated xdial-review marker and optional label sync",
    )
    p_review.add_argument("pr_number", type=int)
    p_review.add_argument("head_sha")
    p_review.add_argument("--event", required=True, choices=["APPROVE", "REQUEST_CHANGES", "COMMENT"])
    p_review.add_argument("--kind", required=True, choices=["bug", "aligned", "product"])
    p_review.add_argument("--verdict", required=True, choices=["pass", "changes_requested", "needs_maintainer"])
    body_group = p_review.add_mutually_exclusive_group(required=True)
    body_group.add_argument("--body", default=None, help="Review body text (real newlines)")
    body_group.add_argument("--body-file", default=None, help="UTF-8 file containing review body, or '-' for stdin")
    p_review.add_argument(
        "--maintainer-confirmed",
        action="store_true",
        help="Required when approving/passing a product PR after explicit maintainer confirmation",
    )
    p_review.add_argument(
        "--delegated-decision",
        action="store_true",
        help="Approve a product PR under the reviewer admin's standing delegation",
    )
    p_review.add_argument(
        "--sync-labels",
        action="store_true",
        help="Synchronize managed review:* labels to match (kind, verdict)",
    )
    p_review.add_argument("--dry-run", action="store_true")
    p_review.set_defaults(func=cmd_post_review)

    p_ext = sub.add_parser(
        "handle-external",
        help="Apply internal-only policy (hold or close with polite notice) to a non-org external fork PR",
    )
    p_ext.add_argument("pr_number", type=int)
    p_ext.add_argument("head_sha")
    p_ext.add_argument("--mode", default=None, choices=["hold", "close"])
    p_ext.add_argument("--dry-run", action="store_true")
    p_ext.set_defaults(func=cmd_handle_external)

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    try:
        return args.func(args)
    except RateLimitError as exc:
        print(f"rate limited: {exc}", file=sys.stderr)
        return RATE_LIMIT_EXIT
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
