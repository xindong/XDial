from __future__ import annotations

import argparse
from datetime import datetime, timedelta, timezone
from functools import partial
import importlib.util
import io
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
from unittest import TestCase, main as unittest_main, mock

ROOT = Path(__file__).resolve().parents[2]
PR_REVIEW_DIR = ROOT / "scripts/pr-review"
if str(PR_REVIEW_DIR) not in sys.path:
    sys.path.insert(0, str(PR_REVIEW_DIR))


def _load_module(name: str, path: Path):
    spec = importlib.util.spec_from_file_location(name, path)
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


cindy_script = _load_module("cindy_script", PR_REVIEW_DIR / "cindy_script.py")
scan = _load_module("xdial_pr_scan", PR_REVIEW_DIR / "scan.py")
watch = _load_module("xdial_pr_watch", PR_REVIEW_DIR / "watch.py")

_evaluate_pr = partial(scan.evaluate_pr, reviewer="review-bot", maintainers={"review-bot"})

SHA_A = "a" * 40
SHA_B = "b" * 40
BASE_SHA = "c" * 40
NOW = datetime(2026, 12, 1, 12, 0, 0, tzinfo=timezone.utc)


def _xdial_main_rules(
    *,
    required_approvals: int = 0,
    extra_unattributed: bool = True,
    require_code_owners: bool = False,
    dismiss_stale: bool = False,
    include_code_scanning: bool = True,
    include_code_quality: bool = True,
    extra_rules: list[dict] | None = None,
) -> list[dict]:
    rules: list[dict] = [
        {"type": "repository_name", "parameters": {"pattern": "^[a-z0-9-]+$"}},
        {"type": "deletion"},
        {"type": "non_fast_forward"},
        {
            "type": "pull_request",
            "parameters": {
                "required_approving_review_count": required_approvals,
                "dismiss_stale_reviews_on_push": dismiss_stale,
                "required_reviewers": [],
                "require_code_owner_review": require_code_owners,
                "require_last_push_approval": False,
                "required_review_thread_resolution": True,
                "require_extra_approval_for_unattributed_changes": extra_unattributed,
                "allowed_merge_methods": ["merge", "squash", "rebase"],
            },
        },
    ]
    if include_code_scanning:
        rules.append(
            {
                "type": "code_scanning",
                "parameters": {
                    "code_scanning_tools": [
                        {
                            "tool": "CodeQL",
                            "security_alerts_threshold": "medium_or_higher",
                            "alerts_threshold": "errors_and_warnings",
                        }
                    ]
                },
            }
        )
    if include_code_quality:
        rules.append({"type": "code_quality", "parameters": {"severity": "warnings"}})
    if extra_rules:
        rules.extend(extra_rules)
    return rules


def _all_ci_checks(
    *,
    include_codeql: bool = False,
    codeql_conclusion: str = "SUCCESS",
    fail_job: str | None = None,
    pending_job: str | None = None,
    started_at: str | None = "2026-12-01T11:00:00Z",
    suite_created_at: str | None = "2026-12-01T11:00:00Z",
) -> list[dict]:
    nodes = []
    for name in scan.REQUIRED_CI_JOBS:
        if name == pending_job:
            nodes.append(
                {
                    "__typename": "CheckRun",
                    "name": name,
                    "status": "QUEUED" if started_at is None else "IN_PROGRESS",
                    "conclusion": None,
                    "startedAt": started_at,
                    "completedAt": None,
                    "checkSuite": {
                        "createdAt": suite_created_at,
                        "workflowRun": {"workflow": {"name": "CI"}},
                    },
                }
            )
        else:
            conclusion = "FAILURE" if name == fail_job else "SUCCESS"
            nodes.append(
                {
                    "__typename": "CheckRun",
                    "name": name,
                    "status": "COMPLETED",
                    "conclusion": conclusion,
                    "startedAt": "2026-12-01T11:00:00Z",
                    "completedAt": "2026-12-01T11:10:00Z",
                    "checkSuite": {
                        "createdAt": "2026-12-01T11:00:00Z",
                        "workflowRun": {"workflow": {"name": "CI"}},
                    },
                }
            )
    if include_codeql:
        nodes.append(
            {
                "__typename": "CheckRun",
                "name": "CodeQL",
                "status": "COMPLETED",
                "conclusion": codeql_conclusion,
                "startedAt": "2026-12-01T11:00:00Z",
                "completedAt": "2026-12-01T11:05:00Z",
                "checkSuite": {"createdAt": "2026-12-01T11:00:00Z", "workflowRun": None},
            }
        )
    return nodes


def _make_pr(
    *,
    number: int = 72,
    author: str = "colleague",
    author_association: str = "MEMBER",
    base_ref: str = "main",
    base_ref_oid: str = BASE_SHA,
    base_branch_head_oid: str = BASE_SHA,
    head_sha: str = SHA_A,
    is_draft: bool = False,
    from_fork: bool = True,
    mergeable: str = "MERGEABLE",
    merge_state_status: str = "CLEAN",
    review_decision: str | None = None,
    labels: list[str] | None = None,
    labels_has_next: bool = False,
    unresolved_threads: int = 0,
    threads_total_count: int | None = None,
    threads_has_next: bool = False,
    reviews: list[dict] | None = None,
    reviews_has_next: bool = False,
    comments: list[dict] | None = None,
    checks: list[dict] | None = None,
    checks_has_next: bool = False,
    pushed_at: str = "2026-12-01T10:00:00Z",
) -> dict:
    threads = [{"isResolved": False, "isOutdated": False} for _ in range(unresolved_threads)]
    return {
        "number": number,
        "title": "fix(core): sample fix",
        "url": f"https://github.com/xindong/XDial/pull/{number}",
        "state": "OPEN",
        "isDraft": is_draft,
        "createdAt": "2026-11-30T00:00:00Z",
        "updatedAt": pushed_at,
        "baseRefName": base_ref,
        "baseRefOid": base_ref_oid,
        "baseRef": {"target": {"oid": base_branch_head_oid}},
        "headRefName": "fix/sample",
        "headRefOid": head_sha,
        "additions": 42,
        "deletions": 7,
        "changedFiles": 2,
        "authorAssociation": author_association,
        "isCrossRepository": from_fork,
        "mergeable": mergeable,
        "mergeStateStatus": merge_state_status,
        "reviewDecision": review_decision,
        "author": {"login": author, "__typename": "User", "id": "user-" + author},
        "labels": {
            "pageInfo": {"hasNextPage": labels_has_next, "endCursor": None},
            "nodes": [{"name": lbl} for lbl in (labels or [])],
        },
        "reviewThreads": {
            "totalCount": len(threads) if threads_total_count is None else threads_total_count,
            "pageInfo": {"hasNextPage": threads_has_next, "endCursor": None},
            "nodes": threads,
        },
        "reviews": {
            "pageInfo": {"hasNextPage": reviews_has_next, "endCursor": None},
            "nodes": reviews or [],
        },
        "comments": {
            "pageInfo": {"hasNextPage": False, "endCursor": None},
            "nodes": comments or [],
        },
        "commits": {
            "nodes": [
                {
                    "commit": {
                        "oid": head_sha,
                        "committedDate": pushed_at,
                        "pushedDate": pushed_at,
                        "statusCheckRollup": {
                            "state": "SUCCESS",
                            "contexts": {
                                "pageInfo": {"hasNextPage": checks_has_next, "endCursor": None},
                                "nodes": checks if checks is not None else _all_ci_checks(),
                            },
                        },
                    }
                }
            ]
        },
    }


def _review(
    *,
    author: str = "review-bot",
    author_association: str = "MEMBER",
    state: str = "COMMENTED",
    commit_oid: str = SHA_A,
    body: str = "",
    submitted_at: str = "2026-12-01T11:30:00Z",
) -> dict:
    return {
        "state": state,
        "body": body,
        "submittedAt": submitted_at,
        "authorAssociation": author_association,
        "author": {"login": author},
        "commit": {"oid": commit_oid},
    }


class AlignedReviewTests(TestCase):
    def test_aligned_approval_and_merge_recheck_the_same_commit(self):
        parser = scan.build_parser()
        paths = [{"filename": "ios/SceneDetails.swift"}, {"filename": "DESIGN.md"}]
        pr = _make_pr(from_fork=False, pushed_at="2020-01-01T00:00:00Z")
        payloads = []

        def submit(cmd, *, stdin_text):
            payload = json.loads(stdin_text)
            payloads.append(payload)
            pr["reviews"]["nodes"].append(_review(state="APPROVED", body=payload["body"]))
            return "{}"

        with (
            mock.patch.object(scan, "load_local_config", return_value={"reviewer": "review-bot"}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr),
            mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
            mock.patch.object(scan, "fetch_branch_rules_state", return_value=([], False)),
            mock.patch.object(scan, "fetch_commit_changed_entries", return_value=(paths, False)) as compare,
            mock.patch.object(scan, "run_gh", side_effect=submit),
            mock.patch.object(sys, "stdout", io.StringIO()),
        ):
            scan.cmd_post_review(parser.parse_args([
                "post-review", "72", SHA_A, "--kind", "aligned", "--event", "APPROVE",
                "--verdict", "pass", "--body", "新增场景详情，读取已提交状态。无数据时展示未知，已覆盖离线场景。",
            ]))
            self.assertEqual(payloads[0]["commit_id"], SHA_A)
            self.assertIn("kind=aligned verdict=pass", payloads[0]["body"])
            self.assertEqual(_evaluate_pr(pr, now=NOW)["action"], "ready_to_merge")
            merge = parser.parse_args(["merge", "72", SHA_A, "--dry-run"])
            self.assertEqual(scan.cmd_merge(merge), 0)
            self.assertEqual(compare.call_count, 2)
            compare.assert_called_with("xindong/XDial", base_sha=BASE_SHA, head_sha=SHA_A, expected_count=2)
            compare.return_value = (paths, True)
            with self.assertRaises(scan.CommandError):
                scan.cmd_merge(merge)
        self.assertEqual(scan.canonical_review_labels("aligned", "pass"), {"review:aligned", "review:approved"})

    def test_aligned_rechecks_membership_independent_of_alias_and_fork_trust(self):
        args = scan.build_parser().parse_args([
            "--reviewer", "review-bot", "post-review", "72", SHA_A, "--kind", "aligned",
            "--event", "APPROVE", "--verdict", "pass", "--body", "ok", "--sync-labels",
        ])
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=aligned verdict=pass -->"
        for association, actor in (
            ("COLLABORATOR", "User"), ("CONTRIBUTOR", "User"), ("NONE", "User"),
            ("MEMBER", "Bot"), ("MEMBER", None),
        ):
            pr = _make_pr(author_association=association)
            pr["author"]["__typename"] = actor
            with (
                self.subTest(association=association, actor=actor),
                mock.patch.object(scan, "load_local_config", return_value={"trusted_fork_authors": ["colleague"]}),
                mock.patch.object(scan, "fetch_single_pr", return_value=pr),
                mock.patch.object(scan, "fetch_maintainers", return_value={"review-bot"}),
                mock.patch.object(scan, "run_gh") as run,
            ):
                with self.assertRaisesRegex(scan.CommandError, "verified organization member"):
                    scan.cmd_post_review(args)
                run.assert_not_called()
                pr["reviews"]["nodes"].append(_review(state="APPROVED", body=marker))
                result = _evaluate_pr(pr, now=NOW, trusted_fork_authors={"colleague"},
                                      author_aliases={"colleague": "Internal"})
                self.assertFalse(result["verified_colleague"])
                self.assertFalse(result["merge_eligibility"]["eligible"])
                self.assertEqual(result["action"], "needs_maintainer")

    def test_sensitive_or_incomplete_files_veto_both_automatic_kinds(self):
        for path in ("DESIGN.md", "docs/plans/mobile.md", "core/engine/network_test.go", "ios/View.swift",
                     "android/MainActivity.java", "macos/Title.swift", "appletv/Label.swift",
                     "core/engine/network.go", "core/libbox/service.go", "patches/sing-tun/0002-fix.patch",
                     "go.mod", "go.sum", "Makefile", "scripts/prepare-patched-go-mod.sh",
                     "scripts/test-windows-preview.ps1", "ios/XDialIOS/Info.plist"):
            self.assertFalse(scan.requires_manual_review(path), path)
        for path in ("docs/product-principles.md", ".GITHUB/workflows/ci.yml", "./.github/CODEOWNERS",
                     "scripts/pr-review/watch.py", "docs/agent/pr-review.md", ".cindy/schedule.json",
                     "AGENTS.md", "macos/Host.entitlements", "android/AndroidManifest.xml",
                     "ios/project.yml", "ios/ExportOptions.plist", "macos/XDial.xcodeproj/project.pbxproj",
                     "scripts/publish-release.py", "scripts/release-contract.sh",
                     "scripts/check-public-content.sh", "packaging/linux/postinst", "",
                     "scripts/check-beta-shared-formats.sh", "scripts/verify-release-helper-source.sh",
                     "scripts/verify-macos-component-names.py", "scripts/verify-macos-deployment-target.py",
                     "scripts/windows_preview.py"):
            self.assertTrue(scan.requires_manual_review(path), path)
        for files in ([{"filename": "a.md", "status": "renamed", "previous_filename": ".github/workflows/ci.yml"}],
                      [{"filename": "a.md", "status": "renamed"}], [], [{"filename": "a.md"}, {}]):
            pr = _make_pr()
            pr["changedFiles"] = len(files)
            with self.subTest(files=files), mock.patch.object(
                scan, "run_gh", return_value=json.dumps({"status": "ahead", "files": files}),
            ), self.assertRaises(scan.CommandError):
                scan.check_auto_review_scope("xindong/XDial", pr)

    def test_main_ci_workflow_is_reviewed_on_its_patch(self):
        self.assertFalse(scan.requires_manual_review(".github/workflows/ci.yml"))
        for path in (".github/workflows/release.yml", ".github/workflows/windows-preview.yml",
                     ".github/actions/package-size/action.yml", ".github/workflows/CI.yml"):
            self.assertTrue(scan.requires_manual_review(path), path)

        base = (
            "name: CI\n"
            "on:\n"
            "  pull_request:\n"
            "permissions:\n"
            "  contents: read\n"
            "jobs:\n"
            "  go:\n"
            "    runs-on: ubuntu-latest\n"
            "    timeout-minutes: 20\n"
            "    permissions:\n"
            "      contents: read\n"
            "    steps:\n"
            "      - uses: actions/checkout@v7\n"
            "        with:\n"
            "          fetch-depth: 0\n"
            "      - name: build\n"
            "        run: make ${{ matrix.make }}\n"
            "      - name: test\n"
            "        run: go test ./a\n"
        )

        def scope(head, status="modified", merge_base="c" * 40):
            pr = _make_pr()
            pr["changedFiles"] = 2
            files = [{"filename": "Makefile", "status": "modified"},
                     {"filename": ".github/workflows/ci.yml", "status": status}]

            def fake_gh(args, **_):
                if "/compare/" in args[-1]:
                    return json.dumps({"status": "ahead", "files": files,
                                       "merge_base_commit": {"sha": merge_base}})
                return base if args[-1].endswith("?ref=" + "c" * 40) else head

            with mock.patch.object(scan, "run_gh", side_effect=fake_gh):
                scan.check_auto_review_scope("xindong/XDial", pr)

        added = "      # new contract\n      - name: contract\n        run: make contract\n"
        for head in (base + added,
                     base.replace("      - name: build", added + "      - name: build"),
                     base.replace("go test ./a", "go test ./a ./b"),
                     base.replace("run: go test ./a", "run: |\n          go vet ./a\n\n          go test ./a"),
                     base.replace("timeout-minutes: 20", "timeout-minutes: 30")):
            with self.subTest(head=head):
                scope(head)
        for old, new in (
            # Only a value under an unchanged sensitive key differs.
            ("permissions:\n  contents: read", "permissions:\n  contents: write"),
            ("      contents: read", "      contents: write"),
            ("permissions:\n  contents: read", '"permissions": write-all'),
            ("  pull_request:", "  pull_request_target:"),
            ("ubuntu-latest", "self-hosted"),
            ("actions/checkout@v7", "someone/checkout@v1"),
            ("fetch-depth: 0", "ref: main"),
            ("make ${{ matrix.make }}", "make ${{ secrets.TOKEN }}"),
            ("run: go test ./a", "run: echo ${{ github.token }}"),
            ("run: go test ./a", "run: go test ./a\n        continue-on-error: true"),
            ("run: go test ./a", "run: go test ./a\n      # note\n        if: false"),
            ("run: go test ./a", "run: go test ./a\n        env:\n          A: b"),
            ("run: go test ./a", 'run: "go test ./a\\"'),
            ("run: go test ./a", "run: &alias go test ./a"),
            ("run: go test ./a", "run: go test ./a\u2028        shell: sh"),
            ("  go:\n", "  extra:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n  go:\n"),
        ):
            with self.subTest(new=new), self.assertRaises(scan.CommandError):
                self.assertIn(old, base)
                scope(base.replace(old, new, 1))
        for kwargs in ({"status": "added"}, {"status": "removed"}, {"status": "renamed"}, {"merge_base": ""}):
            with self.subTest(kwargs=kwargs), self.assertRaises(scan.CommandError):
                scope(base + added, **kwargs)

    def test_aligned_does_not_override_handoff_veto_or_live_gates(self):
        wait = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        final = f"<!-- xdial-review head={SHA_A} base=main kind=aligned verdict=pass -->"
        approval = _review(state="APPROVED", body=final)
        for kwargs in (
            dict(reviews=[_review(body=wait), approval]),
            dict(reviews=[_review(author="alice", state="CHANGES_REQUESTED"), approval]),
            dict(reviews=[_review(state="DISMISSED", body=final)]),
            dict(reviews=[approval], labels=["on-hold"]),
            dict(reviews=[approval], checks=[]),
            dict(reviews=[approval], unresolved_threads=1),
            dict(reviews=[approval], pushed_at=NOW.isoformat()),
            dict(reviews=[approval], base_ref="beta"),
            dict(reviews=[approval], head_sha=SHA_B),
        ):
            with self.subTest(kwargs=kwargs):
                result = _evaluate_pr(_make_pr(**kwargs), maintainers={"alice"}, now=NOW)
                self.assertFalse(result["merge_eligibility"]["eligible"])

    def test_fork_approval_and_label_retry_use_live_protection_rules(self):
        for state in ("COMMENTED", "APPROVED"):
            args = scan.build_parser().parse_args([
                "--reviewer", "review-bot", "post-review", "72", SHA_A, "--kind", "bug",
                "--event", "APPROVE", "--verdict", "pass", "--body", "ok", "--sync-labels",
            ])
            body = f"ok\n\n<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
            review = dict(_review(state=state, body=body), viewerDidAuthor=True)
            pr = _make_pr(merge_state_status="BLOCKED", reviews=[review], pushed_at="2020-01-01T00:00:00Z")
            with (
                self.subTest(state=state),
                mock.patch.object(scan, "load_local_config", return_value={}),
                mock.patch.object(scan, "fetch_single_pr", return_value=pr),
                mock.patch.object(scan, "fetch_maintainers", return_value={"review-bot"}),
                mock.patch.object(scan, "fetch_branch_rules_state", return_value=(None, None)) as rules,
                mock.patch.object(scan, "fetch_commit_changed_entries", return_value=(
                    [{"filename": "a.go"}, {"filename": "b.go"}], False)),
                mock.patch.object(scan, "sync_pr_labels", return_value={}) as sync,
                mock.patch.object(scan, "run_gh", return_value="{}") as publish,
                mock.patch.object(sys, "stdout", io.StringIO()),
            ):
                with self.assertRaises(scan.CommandError):
                    scan.cmd_post_review(args)
                sync.assert_not_called()
                publish.assert_not_called()
                rules.return_value = (_xdial_main_rules(), False)
                self.assertEqual(scan.cmd_post_review(args), 0)
                sync.assert_called_once()
                self.assertEqual(publish.call_count, int(state == "COMMENTED"))

    def test_stale_dispatch_cannot_post_approval_or_labels(self):
        for kind in ("bug", "aligned"):
            args = scan.build_parser().parse_args([
                "--reviewer", "review-bot", "post-review", "72", SHA_A, "--kind", kind,
                "--event", "APPROVE", "--verdict", "pass", "--body", "ok", "--sync-labels",
            ])
            for kwargs in (dict(unresolved_threads=1), dict(checks=[]), dict(mergeable="UNKNOWN"),
                           dict(labels=["hold"]), dict(is_draft=True), dict(base_ref="beta"),
                           dict(reviews=[_review(author="alice", state="CHANGES_REQUESTED")])):
                with (
                    self.subTest(kind=kind, kwargs=kwargs),
                    mock.patch.object(scan, "load_local_config", return_value={}),
                    mock.patch.object(scan, "fetch_single_pr", return_value=_make_pr(**kwargs)),
                    mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
                    mock.patch.object(scan, "run_gh") as run,
                ):
                    with self.assertRaises(scan.CommandError):
                        scan.cmd_post_review(args)
                    run.assert_not_called()


class ReviewMarkerContractTests(TestCase):
    def test_accepts_only_reviewer_submitted_last_line_matching_head_and_base(self):
        marker_line = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        reviews = [
            _review(author="attacker", state="COMMENTED", body=f"LGTM\n{marker_line}"),
            _review(author="review-bot", state="PENDING", body=marker_line),
            _review(author="review-bot", state="COMMENTED", body=f"{marker_line}\nextra trailing text"),
            _review(author="review-bot", state="COMMENTED", commit_oid=SHA_B, body=marker_line),
            _review(
                author="review-bot",
                state="COMMENTED",
                body=f"<!-- xdial-review head={SHA_A} base=xdial-beta kind=bug verdict=pass -->",
            ),
        ]
        self.assertIsNone(scan.parse_review_marker(reviews, head_sha=SHA_A, base_ref="main", reviewer="review-bot"))

        reviews.append(_review(author="review-bot", state="APPROVED", body=f"审核通过\n\n{marker_line}\n  \n"))
        parsed = scan.parse_review_marker(reviews, head_sha=SHA_A, base_ref="main", reviewer="review-bot")
        self.assertIsNotNone(parsed)
        self.assertEqual(parsed.kind, "bug")
        self.assertEqual(parsed.verdict, "pass")
        self.assertEqual(parsed.review_state, "APPROVED")


class MaintainerTests(TestCase):
    @staticmethod
    def _page(permission, login, total=1, more=False):
        return {"repository": {"collaborators": {
            "edges": [{"permission": permission, "node": {"login": login}}],
            "totalCount": total,
            "pageInfo": {"hasNextPage": more, "endCursor": "next" if more else None},
        }}}

    def test_admins_are_resolved_live_and_paginated(self):
        pages = [self._page("MAINTAIN", "writer", 2, True), self._page("ADMIN", "Alex", 2),
                 self._page("ADMIN", "Blair")]
        with mock.patch.object(scan, "run_graphql", side_effect=pages) as query:
            self.assertEqual(scan.fetch_maintainers("org/repo"), {"alex"})
            self.assertEqual(query.call_args.args[1], {"owner": "org", "repo": "repo", "after": "next"})
            self.assertEqual(scan.fetch_maintainers("org/repo"), {"blair"})

    def test_no_personal_fallback_for_missing_or_partial_admin_data(self):
        for data in ({}, self._page("WRITE", "writer"), self._page("ADMIN", "alex", 2)):
            with mock.patch.object(scan, "run_graphql", return_value=data):
                with self.assertRaises(scan.CommandError):
                    scan.fetch_maintainers("org/repo")
        with self.assertRaises(scan.CommandError):
            scan.configured_reviewer({}, None)

    def test_admins_authorize_but_cannot_forge_automation_markers(self):
        wait = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        marker = _review(body=wait, submitted_at="2026-12-01T11:00:00Z")
        for login in ("alice", "bob", "review-bot", "colleague", "guest"):
            with self.subTest(login=login):
                pr = _make_pr(reviews=[marker, _review(author=login, state="APPROVED")])
                result = _evaluate_pr(pr, maintainers={"alice", "bob", "colleague"}, now=NOW)
                self.assertEqual(result["maintainer_approved_on_head"], login in {"alice", "bob"})
        forged = _make_pr(reviews=[_review(author="alice", body=wait)])
        self.assertEqual(_evaluate_pr(forged, maintainers={"alice"}, now=NOW)["action"], "needs_review")

    def test_admin_objection_or_dismissal_prevents_approval(self):
        approval = _review(author="alice", state="APPROVED")
        for login, state in (("bob", "CHANGES_REQUESTED"), ("alice", "DISMISSED")):
            pr = _make_pr(reviews=[approval, _review(author=login, state=state, submitted_at="2026-12-01T11:50:00Z")])
            self.assertFalse(_evaluate_pr(pr, maintainers={"alice", "bob"}, now=NOW)["maintainer_approved_on_head"])

    def test_admin_objection_blocks_clean_bug_until_same_admin_resolves_it(self):
        final = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        for login in ("alice", "review-bot"):
            with self.subTest(login=login):
                reviewers = {"alice", "bob", "review-bot"}
                reviews = [
                    _review(author=login, state="CHANGES_REQUESTED", submitted_at="2026-12-01T11:10:00Z"),
                    _review(author="bob", state="APPROVED"),
                    _review(state="APPROVED", body=final),
                ]
                result = _evaluate_pr(_make_pr(reviews=reviews), maintainers=reviewers, now=NOW)
                self.assertEqual(result["action"], "waiting_author")
                self.assertFalse(result["merge_eligibility"]["eligible"])
                self.assertTrue(any("CHANGES_REQUESTED" in b for b in result["merge_eligibility"]["blockers"]))
                for state in ("APPROVED", "DISMISSED"):
                    resolved = _review(author=login, state=state, submitted_at="2026-12-01T11:45:00Z")
                    result = _evaluate_pr(_make_pr(reviews=reviews + [resolved]), maintainers=reviewers, now=NOW)
                    self.assertTrue(result["merge_eligibility"]["eligible"])

    def test_bug_approval_rechecks_objections_before_posting(self):
        args = scan.build_parser().parse_args([
            "--reviewer", "review-bot", "post-review", "72", SHA_A, "--kind", "bug",
            "--event", "APPROVE", "--verdict", "pass", "--body", "ok",
        ])
        pr = _make_pr(reviews=[_review(author="alice", state="CHANGES_REQUESTED")])
        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr),
            mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
            mock.patch.object(scan, "run_gh") as run,
        ):
            with self.assertRaisesRegex(scan.CommandError, "CHANGES_REQUESTED"):
                scan.cmd_post_review(args)
            run.assert_not_called()

    def test_old_handoff_stays_binding_even_after_automation_pass(self):
        wait = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=needs_dash -->"
        final = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        reviews = [_review(body=wait, submitted_at="2026-12-01T11:00:00Z")]
        result = _evaluate_pr(_make_pr(reviews=reviews, labels=["review:needs-dash"]), now=NOW)
        self.assertEqual(result["action"], "needs_maintainer")
        reviews.append(_review(body=final, state="APPROVED"))
        self.assertFalse(_evaluate_pr(_make_pr(reviews=reviews), now=NOW)["merge_eligibility"]["eligible"])
        reviews.append(_review(author="bob", state="APPROVED", submitted_at="2026-12-01T11:10:00Z"))
        self.assertTrue(_evaluate_pr(_make_pr(reviews=reviews), maintainers={"bob"}, now=NOW)["merge_eligibility"]["eligible"])
        with self.assertRaises(ValueError):
            scan.build_review_body_with_marker("update", head_sha=SHA_A, base_ref="main", kind="bug", verdict="needs_dash")

    def test_non_admin_automation_cannot_authorize_fork_exception(self):
        final = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        pr = _make_pr(
            merge_state_status="BLOCKED", checks=_all_ci_checks(include_codeql=False),
            reviews=[_review(state="APPROVED", body=final)],
        )
        result = _evaluate_pr(
            pr, maintainers={"alice"}, branch_rules=_xdial_main_rules(),
            classic_branch_protection=False, now=NOW,
        )
        self.assertFalse(result["merge_eligibility"]["eligible"])
        self.assertEqual(result["action"], "needs_maintainer")

    def test_legacy_sla_reminder_is_not_sent_again(self):
        with sqlite3.connect(":memory:") as db:
            watch.init_db(db)
            watch._record_sent_sla_kinds(db, 72, SHA_A, ["dash_sla_48h"], NOW.isoformat())
            self.assertEqual(watch._get_sent_sla_kinds(db, 72, SHA_A), {"maintainer_sla_48h"})

    def test_product_confirmation_flag_alone_cannot_approve(self):
        args = scan.build_parser().parse_args([
            "--reviewer", "review-bot", "post-review", "72", SHA_A, "--kind", "product",
            "--event", "APPROVE", "--verdict", "pass", "--maintainer-confirmed", "--body", "ok",
        ])
        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_single_pr", return_value=_make_pr()),
            mock.patch.object(scan, "fetch_maintainers", return_value={"review-bot"}),
            mock.patch.object(scan, "run_gh") as run,
        ):
            with self.assertRaisesRegex(scan.CommandError, "missing explicit"):
                scan.cmd_post_review(args)
            run.assert_not_called()


class DelegatedDecisionTests(TestCase):
    PASS = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=pass decision=delegated -->"
    WAIT = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
    OLD = "2020-01-01T00:00:00Z"

    def _run(self, command, pr, *, config=None, admins=("review-bot",), entries=None, posted=None):
        def gh(cmd, *, stdin_text=None, timeout=None):
            if posted is not None:
                posted.append(json.loads(stdin_text) if stdin_text else cmd)
            return "{}"

        with (
            mock.patch.object(scan, "load_local_config",
                              return_value={"delegated_decisions": True} if config is None else config),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr),
            mock.patch.object(scan, "fetch_maintainers", return_value=set(admins)),
            mock.patch.object(scan, "fetch_branch_rules_state", return_value=(_xdial_main_rules(), False)),
            mock.patch.object(scan, "fetch_commit_changed_entries",
                              return_value=(entries or [{"filename": "ARCHITECTURE.md"}], False)),
            mock.patch.object(scan, "fetch_commit_changed_files",
                              return_value=(scan.extract_changed_paths(entries or [{"filename": "tool.py"}]), False)),
            mock.patch.object(scan, "fetch_action_required_runs",
                              return_value={SHA_A: [{"id": 5, "name": "CI", "head_sha": SHA_A}]}),
            mock.patch.object(scan, "run_gh", side_effect=gh),
            mock.patch.object(sys, "stdout", io.StringIO()),
        ):
            args = scan.build_parser().parse_args(["--reviewer", "review-bot", *command])
            return args.func(args)

    def _approve(self, pr, *extra, kind="product", **kwargs):
        return self._run([
            "post-review", "72", SHA_A, "--kind", kind, "--event", "APPROVE", "--verdict", "pass",
            "--delegated-decision", "--body", "符合产品哲学", *extra,
        ], pr, **kwargs)

    def test_delegated_approval_posts_a_distinct_marker_and_merges(self):
        handed_off = [_review(body=self.WAIT, submitted_at="2026-12-01T11:00:00Z")]
        for reviews, fork in (([], False), (handed_off, False), ([], True)):
            with self.subTest(handed_off=bool(reviews), fork=fork):
                posted = []
                state = "BLOCKED" if fork else "CLEAN"
                pr = _make_pr(reviews=list(reviews), from_fork=fork, merge_state_status=state, pushed_at=self.OLD)
                self.assertEqual(self._approve(pr, posted=posted), 0)
                self.assertEqual(posted[0]["body"].splitlines()[-1], self.PASS)
                pr["reviews"]["nodes"].append(_review(state="APPROVED", body=posted[0]["body"]))
                merged = []
                self.assertEqual(self._run(["merge", "72", SHA_A], pr, posted=merged), 0)
                self.assertEqual("--admin" in merged[0], fork)

    def test_delegation_needs_an_opted_in_current_admin_and_a_colleague(self):
        cases = (
            (dict(), dict(config={}), "not enabled"),
            (dict(), dict(config={"delegated_decisions": "true"}), "not enabled"),
            (dict(), dict(admins=("alice",)), "not enabled"),
            (dict(author_association="COLLABORATOR"), dict(), "organization member"),
            (dict(author="review-bot"), dict(), "self-approval"),
            (dict(checks=_all_ci_checks(fail_job=scan.REQUIRED_CI_JOBS[0])), dict(), "blocked"),
            (dict(unresolved_threads=1), dict(), "blocked"),
            (dict(labels=["on-hold"]), dict(), "blocked"),
            (dict(reviews=[_review(body=self.WAIT)], unresolved_threads=1), dict(), "blocked"),
            (dict(reviews=[_review(body=self.WAIT)], checks=[]), dict(), "blocked"),
            (dict(reviews=[_review(author="alice", state="CHANGES_REQUESTED")]),
             dict(admins=("review-bot", "alice")), "CHANGES_REQUESTED"),
            (dict(base_ref="xdial-beta"), dict(), "requires main"),
            (dict(), dict(entries=[{"filename": "docs/agent/pr-review.md"}]), "sensitive"),
            (dict(), dict(entries=[{"filename": "macos/Host.entitlements"}]), "sensitive"),
            (dict(), dict(entries=[{"filename": "ios/ExportOptions.plist"}]), "sensitive"),
            (dict(), dict(entries=[{"filename": "ios/Profile.mobileprovision"}]), "sensitive"),
            (dict(), dict(entries=[{"filename": "scripts/publish-release.py"}]), "sensitive"),
        )
        for pr_args, run_args, message in cases:
            with self.subTest(pr=pr_args, run=run_args):
                posted = []
                with self.assertRaisesRegex(scan.CommandError, message):
                    self._approve(_make_pr(**{"pushed_at": self.OLD, **pr_args}), posted=posted, **run_args)
                self.assertEqual(posted, [])
        # Platform project/build configs and source files are reviewed on their diff under delegation.
        for path in ("ios/project.yml", "macos/store.yml", "ios/XDialIOS/Info.plist", "android/app/build.gradle",
                     "android/app/src/main/AndroidManifest.xml", "harmony/app/AppScope/app.json5",
                     "harmony/app/entry/src/main/module.json5", "harmony/app/build-profile.json5",
                     "cmd/xdial-wintun/installer/setup.nsi", "macos/Config/Release.xcconfig",
                     "docs/agent/android-release.md", "core/route/router.go"):
            with self.subTest(path=path):
                posted = []
                self.assertEqual(self._approve(_make_pr(pushed_at=self.OLD), posted=posted,
                                               entries=[{"filename": path, "status": "modified"}]), 0)
                self.assertEqual(len(posted), 1)
        for kind, extra in (("bug", []), ("aligned", []), ("product", ["--maintainer-confirmed"])):
            with self.subTest(kind=kind), self.assertRaisesRegex(scan.CommandError, "only applies"):
                self._approve(_make_pr(pushed_at=self.OLD), *extra, kind=kind)

    def test_delegated_marker_never_outlives_the_delegation_or_beats_an_objection(self):
        approval = _review(state="APPROVED", body=self.PASS)
        for name, reviews, kwargs, eligible in (
            ("active", [approval], {}, True),
            ("switched off", [approval], {"delegated": False}, False),
            ("other admin objects", [approval, _review(author="alice", state="CHANGES_REQUESTED")], {}, False),
            ("own objection", [_review(state="CHANGES_REQUESTED", submitted_at="2026-12-01T11:00:00Z"), approval], {}, False),
            ("dismissed", [_review(state="DISMISSED", body=self.PASS)], {}, False),
            ("older than hand-off", [approval, _review(body=self.WAIT, submitted_at="2026-12-01T11:45:00Z")], {}, False),
            ("plain product pass", [_review(state="APPROVED", body=self.PASS.replace(" decision=delegated", ""))], {}, False),
            ("wrong kind after hand-off", [_review(body=self.WAIT, submitted_at="2026-12-01T11:00:00Z"), _review(
                state="APPROVED", body=self.PASS.replace("kind=product", "kind=aligned"))], {}, False),
        ):
            with self.subTest(name=name):
                result = _evaluate_pr(_make_pr(reviews=reviews), maintainers={"review-bot", "alice"}, now=NOW,
                                      **{"delegated": True, **kwargs})
                self.assertEqual(result["merge_eligibility"]["eligible"], eligible)

    def test_merge_rechecks_reserved_paths_and_membership(self):
        merge = ["merge", "72", SHA_A]
        for pr_args, entries, message in (
            ({}, [{"filename": "AGENTS.md"}], "sensitive"),
            ({"author_association": "CONTRIBUTOR", "from_fork": False}, None, "organization member"),
        ):
            posted = []
            pr = _make_pr(reviews=[_review(state="APPROVED", body=self.PASS)], pushed_at=self.OLD, **pr_args)
            with self.subTest(message=message), self.assertRaisesRegex(scan.CommandError, message):
                self._run(merge, pr, entries=entries, posted=posted)
            self.assertEqual(posted, [])

    def test_delegated_workflow_review_and_merge_after_hand_off(self):
        for path, status in ((".github/workflows/harmony-oss-check.yml", "added"),
                             (".github/workflows/preview.yaml", "removed"),
                             (".github/workflows/release.yml", "modified"),
                             (".github/workflows/ci.yml", "modified")):
            with self.subTest(path=path):
                entries = [{"filename": path, "status": status}]
                wait = _review(body=self.WAIT, submitted_at="2026-12-01T11:00:00Z")
                pr = _make_pr(from_fork=False, pushed_at=self.OLD, reviews=[wait],
                              labels=["review:product", "review:needs-maintainer"])
                pr["changedFiles"] = 1
                posted = []
                self.assertEqual(self._approve(pr, entries=entries, posted=posted), 0)
                self.assertEqual(posted[0]["body"].splitlines()[-1], self.PASS)
                pr["reviews"]["nodes"].append(_review(state="APPROVED", body=posted[0]["body"]))
                merged = []
                self.assertEqual(self._run(["merge", "72", SHA_A], pr, entries=entries, posted=merged), 0)
                self.assertNotIn("--admin", merged[0])
                self.assertIn("--match-head-commit", merged[0])
                self.assertIn(SHA_A, merged[0])

    def test_workflow_exception_requires_delegation_and_complete_unreserved_paths(self):
        path = ".github/workflows/manual.yaml"
        workflow = {"filename": path, "status": "added"}
        pr = _make_pr(from_fork=False, pushed_at=self.OLD)
        for kind in ("bug", "aligned"):
            with self.subTest(kind=kind), self.assertRaisesRegex(scan.CommandError, "sensitive"):
                self._run(["post-review", "72", SHA_A, "--event", "APPROVE", "--kind", kind,
                           "--verdict", "pass", "--body", "review"], pr, entries=[workflow])
        with self.assertRaisesRegex(scan.CommandError, "not enabled"):
            self._approve(pr, config={}, entries=[workflow])
        for entries in ([workflow, {"filename": "scripts/pr-review/watch.py"}],
                        [{"filename": path, "status": "renamed", "previous_filename": ".github/CODEOWNERS"}],
                        [{"filename": ".github/actions/run/action.yml", "status": "renamed",
                          "previous_filename": path}]):
            with self.subTest(entries=entries):
                posted = []
                with self.assertRaisesRegex(scan.CommandError, "sensitive"):
                    self._approve(pr, entries=entries, posted=posted)
                approved = _make_pr(from_fork=False, pushed_at=self.OLD,
                                    reviews=[_review(state="APPROVED", body=self.PASS)])
                with self.assertRaisesRegex(scan.CommandError, "sensitive"):
                    self._run(["merge", "72", SHA_A], approved, entries=entries, posted=posted)
                self.assertEqual(posted, [])
        for files in ([workflow], [workflow, {"filename": path, "status": "renamed"}]):
            with self.subTest(files=files), mock.patch.object(
                scan, "run_gh", return_value=json.dumps({"status": "ahead", "files": files}),
            ), self.assertRaisesRegex(scan.CommandError, "incomplete"):
                scan.check_auto_review_scope("xindong/XDial", pr, delegated=True)

    def test_reserved_paths_for_delegation(self):
        for path in (".github/workflows/release.yml", ".github/workflows/preview.yaml"):
            self.assertFalse(scan.reserved_for_admin(path), path)
            self.assertTrue(scan.requires_manual_review(path), path)
        for path in (".github/actions/package-size/action.yml", ".github/workflows/nested/file.yml",
                     ".github/workflows/file.yml.bak", ".github/workflows/run.yml ", ".github/workflows/.yml",
                     ".GITHUB/workflows/test.yml", "./.github/workflows/file.yml", ".github/other.yaml",
                     ".cindy/schedule.json", "docs/agent/pr-review.md", "AGENTS.md",
                     "scripts/pr-review/scan.py", "scripts/tests/test_pr_review.py", "docs/product-principles.md",
                     "scripts/publish-release.py", "scripts/check-public-content.sh", "macos/Host.entitlements",
                     "ios/ExportOptions.plist", "ios/Profile.mobileprovision", "./.GitHub/CODEOWNERS", ""):
            self.assertTrue(scan.reserved_for_admin(path), path)
            self.assertTrue(scan.requires_manual_review(path), path)
        for path in ("ARCHITECTURE.md", "docs/agent/updates.md", "docs/agent/android-release.md",
                     "android/app/build.gradle", "android/app/src/main/AndroidManifest.xml",
                     "ios/project.yml", "macos/store.yml", "ios/XDialIOS/Info.plist",
                     "harmony/app/entry/src/main/module.json5", "cmd/xdial-wintun/installer/setup.nsi",
                     "macos/Config/Release.xcconfig", "packaging/linux/install.sh", ".github/workflows/ci.yml"):
            self.assertFalse(scan.reserved_for_admin(path), path)

    def test_delegated_fork_ci_is_limited_to_colleagues_and_unreserved_paths(self):
        command = ["approve-fork-ci", "72", SHA_A, "--delegated-decision"]
        for entries in ([{"filename": "tool.py"}], [{"filename": "android/app/build.gradle"}],
                        [{"filename": "ios/project.yml", "status": "modified"}]):
            with self.subTest(allowed=entries):
                posted = []
                self.assertEqual(self._run(command, _make_pr(), entries=entries, posted=posted), 0)
                self.assertEqual(len(posted), 1)
        for pr_args, run_args in (
            ({}, {"config": {}}),
            ({}, {"admins": ("alice",)}),
            ({"author_association": "CONTRIBUTOR"}, {}),
            ({}, {"entries": [{"filename": ".github/workflows/ci.yml"}]}),
            ({}, {"entries": [{"filename": ".github/workflows/manual.yaml"}]}),
            ({}, {"entries": [{"filename": "build.sh", "status": "renamed",
                               "previous_filename": ".github/workflows/manual.yml"}]}),
            ({}, {"entries": [{"filename": "scripts/pr-review/scan.py"}]}),
            ({"reviews": [_review(author="alice", state="CHANGES_REQUESTED")]}, {"admins": ("review-bot", "alice")}),
            ({"base_ref": "xdial-beta"}, {}),
            ({}, {"entries": [{"filename": "scripts/publish-release.py", "status": "modified"}]}),
            ({}, {"entries": [{"filename": "tool.py"}, {"filename": "macos/Host.entitlements", "status": "modified"}]}),
            ({}, {"entries": [{"filename": "tool.py"}, {"filename": "ios/ExportOptions.plist", "status": "modified"}]}),
        ):
            posted = []
            with self.subTest(pr=pr_args, run=run_args), self.assertRaisesRegex(scan.CommandError, "delegated scope"):
                self._run(command, _make_pr(**pr_args), posted=posted, **run_args)
            self.assertEqual(posted, [])

    def test_enabling_delegation_wakes_earlier_hand_offs_exactly_once(self):
        wait = _review(body=self.WAIT, submitted_at="2026-12-01T11:00:00Z")
        label = ["review:needs-maintainer"]
        runs = [{"id": 9, "name": "CI", "created_at": "2026-12-01T10:00:00Z"}]
        sensitive = ["scripts/build.sh"]
        for name, pr_args, kwargs in (
            ("product hand-off", dict(reviews=[wait], labels=label), {}),
            ("sensitive fork CI", dict(labels=label, checks=[], reviews=[]),
             dict(action_required_runs=runs, changed_files=sensitive)),
        ):
            with self.subTest(name=name):
                off = _evaluate_pr(_make_pr(**pr_args), now=NOW, **kwargs)
                on = _evaluate_pr(_make_pr(**pr_args), now=NOW, delegated=True, **kwargs)
                self.assertFalse(off["needs_agent"])
                self.assertTrue(on["needs_agent"])
                self.assertFalse(on["retryable"])
                self.assertNotEqual(off["fingerprint"], on["fingerprint"])
                for other in (dict(author_association="COLLABORATOR"), dict(base_ref="xdial-beta")):
                    variant = {**pr_args, **other}
                    if "reviews" in variant and "base_ref" in other:
                        variant["reviews"] = [_review(body=self.WAIT.replace("base=main", "base=xdial-beta"),
                                                      submitted_at="2026-12-01T11:00:00Z")]
                    quiet = _evaluate_pr(_make_pr(**variant), now=NOW, delegated=True, **kwargs)
                    self.assertFalse(quiet["needs_agent"], other)
                    self.assertEqual(quiet["fingerprint"], _evaluate_pr(
                        _make_pr(**variant), now=NOW, **kwargs)["fingerprint"])
        # The wake waits until CI is green, so the single dispatch is not spent on a pending rerun.
        pending = _evaluate_pr(_make_pr(reviews=[wait], labels=label, checks=_all_ci_checks(pending_job=sorted(scan.REQUIRED_CI_JOBS)[0])),
                               now=NOW, delegated=True)
        self.assertEqual(pending["fingerprint"], _evaluate_pr(
            _make_pr(reviews=[wait], labels=label, checks=_all_ci_checks(pending_job=sorted(scan.REQUIRED_CI_JOBS)[0])), now=NOW)["fingerprint"])
        # Every gate post-review enforces keeps the wake unspent; only the all-clear state spends it.
        job = sorted(scan.REQUIRED_CI_JOBS)[0]
        gates = {
            "mergeable unknown": dict(mergeable="UNKNOWN", merge_state_status="UNKNOWN"),
            "open thread": dict(unresolved_threads=1),
            "ci pending": dict(checks=_all_ci_checks(pending_job=job)),
            "ci failed": dict(checks=_all_ci_checks(fail_job=job)),
            "truncated threads": dict(threads_has_next=True),
            "bots still reviewing": dict(pushed_at=(NOW - timedelta(seconds=30)).strftime("%Y-%m-%dT%H:%M:%SZ")),
        }
        clear = _evaluate_pr(_make_pr(reviews=[wait], labels=label), now=NOW, delegated=True)
        for name, blocked_args in gates.items():
            with self.subTest(gate=name):
                pr_args = dict(reviews=[wait], labels=label, **blocked_args)
                held = _evaluate_pr(_make_pr(**pr_args), now=NOW, delegated=True)
                self.assertEqual(held["fingerprint"], _evaluate_pr(_make_pr(**pr_args), now=NOW)["fingerprint"])
                self.assertFalse(held["retryable"])
                # Once the gate clears, the same PR dispatches: the fingerprint differs from the held one.
                self.assertNotEqual(held["fingerprint"], clear["fingerprint"])
        green = _evaluate_pr(_make_pr(reviews=[wait], labels=label), now=NOW, delegated=True)
        self.assertTrue(green["needs_agent"])
        self.assertNotEqual(green["fingerprint"], _evaluate_pr(_make_pr(reviews=[wait], labels=label), now=NOW)["fingerprint"])
        # The 48 hour reminder was already used up before delegation was enabled.
        pr = _make_pr(reviews=[wait], labels=label, pushed_at="2026-11-25T00:00:00Z")
        client, writer = _make_mock_client(2)
        with sqlite3.connect(":memory:") as db:
            watch.init_db(db)
            watch._record_sent_sla_kinds(db, 72, SHA_A, ["maintainer_sla_48h"], NOW.isoformat())
            for minutes in (0, 45, 90):
                scanned = (NOW + timedelta(minutes=minutes)).isoformat()
                waiting = _evaluate_pr(pr, now=NOW + timedelta(minutes=minutes))
                self.assertEqual(watch.process_report(db, client, {"scanned_at": scanned, "prs": [waiting]}, ROOT)["dispatched"], [])
            woken = _evaluate_pr(pr, now=NOW + timedelta(minutes=90), delegated=True)
            for minutes in (91, 150, 300):
                scanned = (NOW + timedelta(minutes=minutes)).isoformat()
                result = watch.process_report(db, client, {"scanned_at": scanned, "prs": [woken]}, ROOT)
                self.assertEqual(result["dispatched"], [72] if minutes == 91 else [])
        sent = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(sent), 1)
        self.assertIn("授权开启或范围扩大后的唯一一次重新审核", sent[0]["params"]["message"])

    def test_widening_delegated_scope_rewakes_previously_woken_hand_offs_once(self):
        wait = _review(body=self.WAIT, submitted_at="2026-12-01T11:00:00Z")
        label = ["review:needs-maintainer"]
        runs = [{"id": 9, "name": "CI", "created_at": "2026-12-01T10:00:00Z"}]
        cases = (
            ("product hand-off", _make_pr(reviews=[wait], labels=label), {}),
            ("sensitive fork CI", _make_pr(labels=label, checks=[], reviews=[]),
             dict(action_required_runs=runs, changed_files=["android/app/build.gradle"])),
        )
        for name, pr, kwargs in cases:
            with self.subTest(case=name):
                # Prior v1 delegated wake used boolean True; non-delegated fingerprints stay untouched.
                with mock.patch.multiple(scan, DELEGATED_SCOPE_VERSION=True, DELEGATED_FORK_CI_SCOPE_VERSION=True):
                    off_v1 = _evaluate_pr(pr, now=NOW, delegated=False, **kwargs)
                    on_v1 = _evaluate_pr(pr, now=NOW, delegated=True, **kwargs)
                off_v2 = _evaluate_pr(pr, now=NOW, delegated=False, **kwargs)
                on_v2 = _evaluate_pr(pr, now=NOW, delegated=True, **kwargs)
                self.assertEqual(off_v1["fingerprint"], off_v2["fingerprint"])
                self.assertNotEqual(on_v1["fingerprint"], on_v2["fingerprint"])
                self.assertFalse(on_v2["retryable"])

                client, _ = _make_mock_client(3)
                with sqlite3.connect(":memory:") as db:
                    watch.init_db(db)
                    self.assertEqual(
                        watch.process_report(db, client, {"scanned_at": NOW.isoformat(), "prs": [on_v1]}, ROOT)["dispatched"],
                        [72],
                    )
                    # Repeated v1 scan is skipped.
                    self.assertEqual(
                        watch.process_report(
                            db, client, {"scanned_at": (NOW + timedelta(minutes=45)).isoformat(), "prs": [on_v1]}, ROOT
                        )["dispatched"],
                        [],
                    )
                    # Rule upgrade re-dispatches the same head SHA exactly once.
                    self.assertEqual(
                        watch.process_report(
                            db, client, {"scanned_at": (NOW + timedelta(minutes=60)).isoformat(), "prs": [on_v2]}, ROOT
                        )["dispatched"],
                        [72],
                    )
                    # Subsequent scans stay silent.
                    self.assertEqual(
                        watch.process_report(
                            db, client, {"scanned_at": (NOW + timedelta(minutes=120)).isoformat(), "prs": [on_v2]}, ROOT
                        )["dispatched"],
                        [],
                    )

    def test_workflow_upgrade_revisits_a_reminded_pr_without_reissuing_the_sla_or_fork_approval(self):
        wait = _review(body=self.WAIT, submitted_at="2026-11-28T11:00:00Z")
        pr = _make_pr(reviews=[wait], labels=["review:needs-maintainer"], from_fork=False, pushed_at=self.OLD)
        fork = _make_pr(number=73, labels=["review:needs-maintainer"], checks=[])
        pending = dict(action_required_runs=[{"id": 9, "name": "CI", "created_at": "2026-12-01T11:55:00Z"}],
                       changed_files=[".github/workflows/check.yml"])
        with mock.patch.object(scan, "DELEGATED_SCOPE_VERSION", 2):
            previous = _evaluate_pr(pr, now=NOW, delegated=True)
            old_fork = _evaluate_pr(fork, now=NOW, delegated=True, **pending)
        current = _evaluate_pr(pr, now=NOW, delegated=True)
        self.assertEqual(current["sla_alerts"][0]["kind"], "maintainer_sla_48h")
        self.assertEqual(old_fork["fingerprint"], _evaluate_pr(fork, now=NOW, delegated=True, **pending)["fingerprint"])
        client, writer = _make_mock_client(2)
        with sqlite3.connect(":memory:") as db:
            watch.init_db(db)
            for minutes, item, expected in ((0, previous, [72]), (15, current, [72]), (60, current, [])):
                report = {"scanned_at": (NOW + timedelta(minutes=minutes)).isoformat(), "prs": [item]}
                self.assertEqual(watch.process_report(db, client, report, ROOT)["dispatched"], expected)
        prompts = [json.loads(line)["params"]["message"] for line in writer.getvalue().splitlines() if line.strip()]
        self.assertIn("本轮同时有一次性 SLA 提醒", prompts[0])
        self.assertNotIn("本轮同时有一次性 SLA 提醒", prompts[1])
        self.assertIn("授权开启或范围扩大后的唯一一次重新审核", prompts[1])

    def test_prompt_decides_instead_of_asking_only_when_delegated(self):
        for delegated in (False, True):
            item = _evaluate_pr(_make_pr(), now=NOW, delegated=delegated)
            prompt = watch.build_dispatch_prompt(item, ROOT)
            self.assertEqual("--delegated-decision" in prompt, delegated)
            self.assertEqual("含手动验证、发布和主 CI" in prompt, delegated)
            self.assertEqual("不涉及任何 GitHub 工作流" in prompt, delegated)
            self.assertEqual("给编号选项与推荐项" in prompt, not delegated)
            sla = watch.build_sla_instructions(["author_sla_14d"], ROOT, 72, SHA_A, delegated=delegated)
            self.assertEqual("on-hold" in sla, delegated)


class AuthorDecisionTests(TestCase):
    @staticmethod
    def own_pr(login="review-bot", **kwargs):
        actor = {"__typename": "User", "id": "user-1", "login": login}
        review = _review(author=login, body=f"<!-- xdial-maintainer-decision head={SHA_A} base=main decision=merge -->")
        review["author"] = dict(actor)
        pr = _make_pr(author=login, reviews=[review], **kwargs)
        pr["author"] = actor
        return pr

    def test_skipped_author_can_opt_in_through_scan_and_normal_merge(self):
        pr = self.own_pr()
        unsigned = self.own_pr()
        unsigned["reviews"]["nodes"] = []
        config = {"reviewer": "review-bot", "skip_authors": ["review-bot"]}
        parser = scan.build_parser()
        output = io.StringIO()
        with (
            mock.patch.object(scan, "load_local_config", return_value=config),
            mock.patch.object(scan, "fetch_open_prs", return_value=[pr, unsigned]),
            mock.patch.object(scan, "fetch_action_required_runs", return_value={}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr),
            mock.patch.object(scan, "fetch_maintainers", return_value={"review-bot"}) as admins,
            mock.patch.object(scan, "fetch_branch_rules_state", return_value=([], False)),
            mock.patch.object(scan, "run_gh") as run,
            mock.patch.object(sys, "stdout", output),
        ):
            scan.cmd_scan(parser.parse_args(["scan"]))
            item, = json.loads(output.getvalue())["prs"]
            self.assertEqual(item["action"], "ready_to_merge")
            prompt = watch.build_dispatch_prompt(item, ROOT)
            self.assertIn(f"scan.py merge 72 {SHA_A}", prompt)
            self.assertNotIn("post-review", prompt)
            scan.cmd_merge(parser.parse_args(["merge", "72", SHA_A]))
            self.assertIn("--match-head-commit", run.call_args.args[0])
            self.assertNotIn("--admin", run.call_args.args[0])
            admins.return_value = {"other"}
            with self.assertRaises(scan.CommandError):
                scan.cmd_merge(parser.parse_args(["merge", "72", SHA_A]))
            self.assertEqual(run.call_count, 1)

    def test_admin_author_decision_with_other_automation_login_and_strict_binding(self):
        pr = self.own_pr("alice")
        item = _evaluate_pr(pr, maintainers={"alice"}, now=NOW)
        self.assertTrue(item["merge_eligibility"]["eligible"])
        self.assertFalse(_evaluate_pr(pr, now=NOW)["merge_eligibility"]["eligible"])
        review = pr["reviews"]["nodes"][0]
        for field, invalid in [
            ("author", {**review["author"], "__typename": "Bot"}),
            ("author", {**review["author"], "id": "different"}),
            ("commit", {"oid": SHA_B}), ("state", "PENDING"), ("state", "APPROVED"),
            ("body", review["body"].replace("main ", "dev ")),
            ("body", review["body"].replace(SHA_A, SHA_B)),
            ("body", review["body"] + " extra"), ("submittedAt", "bad"),
            ("submittedAt", "2099-01-01T00:00:00Z"), ("submittedAt", "2026-12-01T09:00:00Z"),
        ]:
            with self.subTest(field=field), mock.patch.dict(review, {field: invalid}):
                self.assertFalse(_evaluate_pr(pr, maintainers={"alice"}, now=NOW)["merge_eligibility"]["eligible"])
        with self.assertRaises(ValueError):
            scan.build_review_body_with_marker(review["body"], head_sha=SHA_A, base_ref="main", kind="bug", verdict="pass")

    def test_author_decision_does_not_clear_merge_gates(self):
        for kwargs in [
            {"review_decision": "REVIEW_REQUIRED"}, {"merge_state_status": "BLOCKED"},
            {"labels": ["on-hold"]}, {"unresolved_threads": 1}, {"checks": []},
            {"is_draft": True}, {"reviews_has_next": True},
        ]:
            with self.subTest(kwargs=kwargs):
                self.assertFalse(_evaluate_pr(self.own_pr(**kwargs), now=NOW)["merge_eligibility"]["eligible"])
        pr = self.own_pr()
        pr["reviews"]["nodes"].append(_review(author="bob", state="CHANGES_REQUESTED"))
        item = _evaluate_pr(pr, maintainers={"review-bot", "bob"}, now=NOW)
        self.assertFalse(item["merge_eligibility"]["eligible"])
        self.assertEqual(item["action"], "waiting_author")


class ForkCISafetyTests(TestCase):
    def test_blocks_sensitive_paths_including_case_variants_even_for_org_members(self):
        for bad_path in (
            ".github/workflows/ci.yml",
            "./.github/workflows/ci.yml",
            "/.github/actions/package-size/action.yml",
            ".GITHUB/workflows/ci.yml",
            "Makefile",
            "makefile",
            "scripts/build-android.py",
            "tools/helper.go",
            "go.mod",
            "Go.Mod",
            "third_party/sing-box/foo.go",
            "macos/project.yml",
            "android/app/build.gradle.kts",
            "macos/run.sh",
        ):
            safe, reasons = scan.classify_fork_ci_safety(
                author="alice",
                author_association="MEMBER",
                changed_files=["core/config/generator.go", bad_path],
            )
            self.assertFalse(safe, f"expected {bad_path} to be blocked")
            self.assertTrue(any("sensitive" in r for r in reasons))

    def test_rename_from_sensitive_path_and_truncated_file_list_are_blocked(self):
        paths = scan.extract_changed_paths(
            [
                {"filename": "docs/old-build.txt", "previous_filename": "Makefile"},
                {"filename": "core/config/generator.go"},
            ]
        )
        self.assertIn("Makefile", paths)
        self.assertIn("docs/old-build.txt", paths)
        safe, reasons = scan.classify_fork_ci_safety(
            author="alice",
            author_association="MEMBER",
            changed_files=paths,
        )
        self.assertFalse(safe)
        self.assertTrue(any("Makefile" in r for r in reasons))

        safe_trunc, reasons_trunc = scan.classify_fork_ci_safety(
            author="alice",
            author_association="MEMBER",
            changed_files=["core/config/generator.go"],
            files_truncated=True,
        )
        self.assertFalse(safe_trunc)
        self.assertTrue(any("truncated" in r for r in reasons_trunc))

    def test_blocks_untrusted_first_time_author_unless_locally_trusted(self):
        safe, reasons = scan.classify_fork_ci_safety(
            author="newcomer",
            author_association="FIRST_TIME_CONTRIBUTOR",
            changed_files=["macos/Shared/LocalSOCKSShare.swift"],
        )
        self.assertFalse(safe)
        self.assertTrue(any("untrusted" in r for r in reasons))

        safe_trusted, reasons_trusted = scan.classify_fork_ci_safety(
            author="newcomer",
            author_association="NONE",
            changed_files=["macos/Shared/LocalSOCKSShare.swift"],
            trusted_fork_authors={"newcomer"},
        )
        self.assertTrue(safe_trusted)
        self.assertEqual(reasons_trusted, [])

    def test_allows_member_with_pure_app_and_core_files(self):
        safe, reasons = scan.classify_fork_ci_safety(
            author="howardzhaoyuyao",
            author_association="MEMBER",
            changed_files=["core/config/generator.go", "core/libbox/mobile_underlay_dns.go"],
        )
        self.assertTrue(safe)
        self.assertEqual(reasons, [])


class StateMachineAndMergeGateTests(TestCase):
    def test_fork_bug_pr_uses_narrow_admin_codeql_exception_only_when_all_rules_verified(self):
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        rules = _xdial_main_rules()

        pr_unapproved = _make_pr(
            from_fork=True,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[_review(state="COMMENTED", body=marker)],
        )
        ev_unapproved = _evaluate_pr(
            pr_unapproved,
            branch_rules=rules,
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertEqual(ev_unapproved["action"], "ready_to_merge")
        self.assertTrue(ev_unapproved["merge_eligibility"]["needs_approval_only"])
        self.assertFalse(ev_unapproved["merge_eligibility"]["eligible"])

        pr_approved = _make_pr(
            from_fork=True,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[_review(state="APPROVED", body=marker)],
        )
        ev_approved = _evaluate_pr(
            pr_approved,
            branch_rules=rules,
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertEqual(ev_approved["action"], "ready_to_merge")
        self.assertTrue(ev_approved["merge_eligibility"]["eligible"])
        self.assertEqual(ev_approved["merge_eligibility"]["merge_mode"], "admin_fork_codeql")

    def test_admin_fork_codeql_fails_closed_when_rules_missing_or_any_other_rule_unsatisfied(self):
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        base_pr = _make_pr(
            from_fork=True,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[_review(state="APPROVED", body=marker)],
        )

        # 1. Missing branch rules -> fail closed
        ev_no_rules = _evaluate_pr(base_pr, branch_rules=None, classic_branch_protection=False, now=NOW)
        self.assertFalse(ev_no_rules["merge_eligibility"]["eligible"])
        self.assertEqual(ev_no_rules["action"], "blocked_merge_gate")

        # 2. Classic branch protection enabled or unknown -> fail closed
        for classic in (True, None):
            ev_classic = _evaluate_pr(
                base_pr,
                branch_rules=_xdial_main_rules(),
                classic_branch_protection=classic,
                now=NOW,
            )
            self.assertFalse(ev_classic["merge_eligibility"]["eligible"])

        # 3. No CodeQL / code_quality rule on base -> BLOCKED must be something else -> fail closed
        ev_no_cq = _evaluate_pr(
            base_pr,
            branch_rules=_xdial_main_rules(include_code_scanning=False, include_code_quality=False),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_no_cq["merge_eligibility"]["eligible"])

        # 4. Unpassed required status check in ruleset -> fail closed
        ev_req_check = _evaluate_pr(
            base_pr,
            branch_rules=_xdial_main_rules(
                extra_rules=[
                    {
                        "type": "required_status_checks",
                        "parameters": {
                            "strict_required_status_checks_policy": False,
                            "required_status_checks": [{"context": "Extra Security Gate"}],
                        },
                    }
                ]
            ),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_req_check["merge_eligibility"]["eligible"])
        self.assertTrue(any("Extra Security Gate" in b for b in ev_req_check["merge_eligibility"]["blockers"]))

        # 5. Strict required status checks must prove base ancestry (behind_by == 0), not equal baseRefOid
        strict_rules = _xdial_main_rules(
            extra_rules=[
                {
                    "type": "required_status_checks",
                    "parameters": {
                        "strict_required_status_checks_policy": True,
                        "required_status_checks": [{"context": "Go (lint + vet + test)"}],
                    },
                }
            ]
        )
        # Even when baseRefOid == baseRef.target.oid, behind_by=None or behind_by>0 MUST fail closed
        for behind in (None, 2):
            ev_strict = _evaluate_pr(
                base_pr,
                branch_rules=strict_rules,
                classic_branch_protection=False,
                base_behind_by=behind,
                now=NOW,
            )
            self.assertFalse(ev_strict["merge_eligibility"]["eligible"], f"expected behind_by={behind} to fail closed")
        # Only behind_by == 0 proves base tip is an ancestor of head_sha
        ev_strict_ok = _evaluate_pr(
            base_pr,
            branch_rules=strict_rules,
            classic_branch_protection=False,
            base_behind_by=0,
            now=NOW,
        )
        self.assertTrue(ev_strict_ok["merge_eligibility"]["eligible"])
        self.assertEqual(ev_strict_ok["merge_eligibility"]["merge_mode"], "admin_fork_codeql")

        # 6. Extra approval count (1 + 1 unattributed = 2) not met by 1 approval or outside NONE user
        pr_outside_approver = _make_pr(
            from_fork=True,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[
                _review(author="review-bot", author_association="MEMBER", state="APPROVED", body=marker),
                _review(author="stranger", author_association="NONE", state="APPROVED", body="LGTM"),
            ],
        )
        ev_two_needed = _evaluate_pr(
            pr_outside_approver,
            branch_rules=_xdial_main_rules(required_approvals=1, extra_unattributed=True),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_two_needed["merge_eligibility"]["eligible"])

        # 7. Unsupported branch rule (e.g. required_signatures) -> fail closed even for unapproved bug PR
        ev_sig = _evaluate_pr(
            _make_pr(
                from_fork=True,
                merge_state_status="BLOCKED",
                checks=_all_ci_checks(include_codeql=False),
                reviews=[_review(state="COMMENTED", body=marker)],
            ),
            branch_rules=_xdial_main_rules(extra_rules=[{"type": "required_signatures"}]),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_sig["merge_eligibility"]["needs_approval_only"])
        self.assertEqual(ev_sig["action"], "blocked_merge_gate")

        # 8. Active CHANGES_REQUESTED from another maintainer -> fail closed
        pr_other_cr = _make_pr(
            from_fork=True,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[
                _review(author="review-bot", author_association="MEMBER", state="APPROVED", body=marker),
                _review(author="maintainer2", author_association="MEMBER", state="CHANGES_REQUESTED", body="Fix X"),
            ],
        )
        ev_cr = _evaluate_pr(
            pr_other_cr,
            branch_rules=_xdial_main_rules(),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_cr["merge_eligibility"]["eligible"])
        self.assertTrue(any("CHANGES_REQUESTED" in b for b in ev_cr["merge_eligibility"]["blockers"]))

        # 9. Non-CodeQL code_scanning tool -> fail closed
        ev_semgrep = _evaluate_pr(
            base_pr,
            branch_rules=_xdial_main_rules(
                include_code_scanning=False,
                extra_rules=[
                    {
                        "type": "code_scanning",
                        "parameters": {"code_scanning_tools": [{"tool": "Semgrep"}]},
                    }
                ],
            ),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev_semgrep["merge_eligibility"]["eligible"])

    def test_same_repo_pr_blocked_by_codeql_is_never_bypassed(self):
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        pr = _make_pr(
            from_fork=False,
            merge_state_status="BLOCKED",
            checks=_all_ci_checks(include_codeql=False),
            reviews=[_review(state="APPROVED", body=marker)],
        )
        ev = _evaluate_pr(
            pr,
            branch_rules=_xdial_main_rules(),
            classic_branch_protection=False,
            now=NOW,
        )
        self.assertFalse(ev["merge_eligibility"]["eligible"])
        self.assertEqual(ev["action"], "blocked_merge_gate")

    def test_truncated_collections_block_merge_even_when_first_page_looks_clean(self):
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        cases = [
            ("reviewThreads", _make_pr(threads_total_count=105, reviews=[_review(state="APPROVED", body=marker)])),
            ("labels", _make_pr(labels_has_next=True, reviews=[_review(state="APPROVED", body=marker)])),
            ("reviews", _make_pr(reviews_has_next=True, reviews=[_review(state="APPROVED", body=marker)])),
            (
                "statusCheckRollup.contexts",
                _make_pr(checks_has_next=True, reviews=[_review(state="APPROVED", body=marker)]),
            ),
        ]
        for field, pr in cases:
            ev = _evaluate_pr(
                pr,
                branch_rules=_xdial_main_rules(),
                classic_branch_protection=False,
                now=NOW,
            )
            self.assertIn(field, ev["truncated_fields"])
            self.assertFalse(ev["merge_eligibility"]["eligible"], f"expected truncation of {field} to block merge")
            self.assertEqual(ev["action"], "blocked_merge_gate")

    def test_hydrate_pr_connections_paginates_all_collections(self):
        pr = _make_pr(
            number=99,
            labels=["review:bug"],
            labels_has_next=True,
            threads_total_count=2,
            threads_has_next=True,
            reviews=[_review(state="COMMENTED", body="first")],
            reviews_has_next=True,
            checks=_all_ci_checks(),
            checks_has_next=True,
        )
        pr["labels"]["pageInfo"]["endCursor"] = "cur-lbl"
        pr["reviewThreads"]["nodes"] = [{"isResolved": True, "isOutdated": False}]
        pr["reviewThreads"]["pageInfo"]["endCursor"] = "cur-thr"
        pr["reviews"]["pageInfo"]["endCursor"] = "cur-rev"
        pr["commits"]["nodes"][0]["commit"]["statusCheckRollup"]["contexts"]["pageInfo"]["endCursor"] = "cur-chk"

        def fake_graphql(query: str, variables: dict, timeout: int = 90):
            if "labels(" in query:
                return {
                    "repository": {
                        "pullRequest": {
                            "labels": {
                                "pageInfo": {"hasNextPage": False, "endCursor": None},
                                "nodes": [{"name": "on-hold"}],
                            }
                        }
                    }
                }
            if "reviewThreads(" in query:
                return {
                    "repository": {
                        "pullRequest": {
                            "reviewThreads": {
                                "totalCount": 2,
                                "pageInfo": {"hasNextPage": False, "endCursor": None},
                                "nodes": [{"isResolved": False, "isOutdated": False}],
                            }
                        }
                    }
                }
            if "reviews(" in query:
                return {
                    "repository": {
                        "pullRequest": {
                            "reviews": {
                                "pageInfo": {"hasNextPage": False, "endCursor": None},
                                "nodes": [_review(state="APPROVED", body="second")],
                            }
                        }
                    }
                }
            if "object(oid:" in query:
                return {
                    "repository": {
                        "object": {
                            "statusCheckRollup": {
                                "contexts": {
                                    "pageInfo": {"hasNextPage": False, "endCursor": None},
                                    "nodes": [
                                        {
                                            "__typename": "CheckRun",
                                            "name": "Extra Check",
                                            "status": "COMPLETED",
                                            "conclusion": "FAILURE",
                                            "startedAt": "2026-12-01T11:00:00Z",
                                            "completedAt": "2026-12-01T11:10:00Z",
                                            "checkSuite": {"createdAt": "2026-12-01T11:00:00Z", "workflowRun": None},
                                        }
                                    ],
                                }
                            }
                        }
                    }
                }
            raise AssertionError(f"unexpected query: {query}")

        with mock.patch.object(scan, "run_graphql", side_effect=fake_graphql):
            hydrated = scan.hydrate_pr_connections("xindong/XDial", pr)

        self.assertEqual(scan.detect_pr_truncation(hydrated), [])
        ev = _evaluate_pr(hydrated, now=NOW)
        self.assertIn("on-hold", ev["labels"])
        self.assertEqual(ev["unresolved_threads"], 1)
        self.assertTrue(any("Extra Check" in f for f in ev["checks"]["failed_checks"]))

    def test_distinct_workflows_with_same_check_name_do_not_clobber_failures(self):
        checks = _all_ci_checks() + [
            {
                "__typename": "CheckRun",
                "name": "Analyze (go)",
                "status": "COMPLETED",
                "conclusion": "FAILURE",
                "startedAt": "2026-12-01T11:00:00Z",
                "completedAt": "2026-12-01T11:05:00Z",
                "checkSuite": {
                    "createdAt": "2026-12-01T11:00:00Z",
                    "workflowRun": {"workflow": {"name": "CodeQL - Code Quality"}},
                },
            },
            {
                "__typename": "CheckRun",
                "name": "Analyze (go)",
                "status": "COMPLETED",
                "conclusion": "SUCCESS",
                "startedAt": "2026-12-01T11:00:00Z",
                "completedAt": "2026-12-01T11:06:00Z",
                "checkSuite": {
                    "createdAt": "2026-12-01T11:00:00Z",
                    "workflowRun": {"workflow": {"name": "CodeQL"}},
                },
            },
        ]
        summary = scan.summarize_checks(_make_pr(checks=checks))
        self.assertFalse(summary["all_required_green"])
        self.assertTrue(any("CodeQL - Code Quality/Analyze (go)" in f for f in summary["failed_checks"]))

    def test_final_review_waits_silently_until_author_clears_ci_threads_conflicts_and_bots(self):
        t_70m_ago = (NOW - timedelta(minutes=70)).isoformat().replace("+00:00", "Z")
        t_20m_ago = (NOW - timedelta(minutes=20)).isoformat().replace("+00:00", "Z")
        greptile_done = {"author": {"login": "greptile-apps[bot]"}, "body": f"Reviewed {SHA_A}"}
        codex_done = {
            "author": {"login": "chatgpt-codex-connector[bot]"},
            "body": f'{{"commit_sha":"{SHA_A}","status":"completed"}}',
        }

        cases = [
            ("failed CI", dict(checks=_all_ci_checks(fail_job="Go (lint + vet + test)")), "blocked_ci_failed"),
            ("unresolved threads", dict(unresolved_threads=2), "waiting_author"),
            (
                "pending CI",
                dict(checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at="2026-12-01T11:55:00Z")),
                "waiting_ci",
            ),
            ("conflict", dict(mergeable="CONFLICTING"), "blocked_conflict"),
            ("bots still running", dict(pushed_at=t_20m_ago, comments=[greptile_done]), "waiting_bots"),
        ]
        for label, kwargs, expected in cases:
            with self.subTest(label):
                ev = _evaluate_pr(_make_pr(**kwargs), now=NOW)
                self.assertEqual(ev["action"], expected)
                self.assertFalse(ev["needs_agent"])
                self.assertEqual(ev["sla_alerts"], [])

        # Everything cleared and both bots done on a fresh head -> final review dispatched.
        ev_ready = _evaluate_pr(
            _make_pr(pushed_at=t_20m_ago, comments=[greptile_done, codex_done]), now=NOW
        )
        self.assertEqual(ev_ready["action"], "needs_review")
        self.assertTrue(ev_ready["needs_agent"])

        # An offline bot never blocks forever: after 60 minutes the final review proceeds.
        ev_bot_timeout = _evaluate_pr(_make_pr(pushed_at=t_70m_ago, comments=[greptile_done]), now=NOW)
        self.assertEqual(ev_bot_timeout["action"], "needs_review")

        # Waiting on the author past 7 days triggers the one-off reminder.
        t_8d_ago = (NOW - timedelta(days=8)).isoformat().replace("+00:00", "Z")
        ev_stale = _evaluate_pr(
            _make_pr(pushed_at=t_8d_ago, checks=_all_ci_checks(fail_job="Go (lint + vet + test)")), now=NOW
        )
        self.assertEqual([a["kind"] for a in ev_stale["sla_alerts"]], ["author_sla_7d"])
        self.assertTrue(ev_stale["needs_agent"])
        self.assertFalse(ev_stale["retryable"])

    def test_product_needs_maintainer_and_approval_wait_for_ci(self):

        # 2. Product PR waiting on a maintainer while CI is still running stays in needs_maintainer (with 48h SLA)
        t_49h_ago = (NOW - timedelta(hours=49)).isoformat().replace("+00:00", "Z")
        marker_wait = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        pr_product_pending = _make_pr(
            checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at="2026-12-01T11:55:00Z"),
            reviews=[_review(state="COMMENTED", body=marker_wait, submitted_at=t_49h_ago)],
        )
        ev_product = _evaluate_pr(pr_product_pending, now=NOW)
        self.assertEqual(ev_product["action"], "needs_maintainer")
        self.assertEqual([a["kind"] for a in ev_product["sla_alerts"]], ["maintainer_sla_48h"])
        self.assertTrue(ev_product["needs_agent"])

        # 3. Once a maintainer approves while CI is still running, PR waits for CI (does not merge prematurely)
        pr_approved_pending = _make_pr(
            checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at="2026-12-01T11:55:00Z"),
            reviews=[
                _review(state="COMMENTED", body=marker_wait, submitted_at="2026-12-01T11:00:00Z"),
                _review(state="APPROVED", body="LGTM", submitted_at="2026-12-01T11:50:00Z"),
            ],
        )
        ev_approved_pending = _evaluate_pr(pr_approved_pending, now=NOW)
        self.assertEqual(ev_approved_pending["action"], "waiting_ci")
        self.assertFalse(ev_approved_pending["needs_agent"])
        self.assertFalse(ev_approved_pending["merge_eligibility"]["eligible"])

    def test_missing_or_queued_ci_without_started_at_triggers_ci_pending_stale(self):
        marker_pass = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        t_45m_ago = (NOW - timedelta(minutes=45)).isoformat().replace("+00:00", "Z")
        t_5m_ago = (NOW - timedelta(minutes=5)).isoformat().replace("+00:00", "Z")

        # 1. Completely missing required CI jobs -> falls back to pushed_at -> triggers ci_pending_stale
        pr_missing = _make_pr(
            checks=[],
            pushed_at=t_45m_ago,
            reviews=[_review(state="APPROVED", body=marker_pass)],
        )
        ev_missing = _evaluate_pr(pr_missing, now=NOW)
        self.assertEqual(ev_missing["action"], "waiting_ci")
        self.assertEqual([a["kind"] for a in ev_missing["sla_alerts"]], ["ci_pending_stale"])
        self.assertTrue(ev_missing["needs_agent"])

        # 2. Queued check with startedAt=None and no suite timestamp -> falls back to pushed_at
        pr_queued_no_ts = _make_pr(
            checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at=None, suite_created_at=None),
            pushed_at=t_45m_ago,
            reviews=[_review(state="APPROVED", body=marker_pass)],
        )
        ev_queued_no_ts = _evaluate_pr(pr_queued_no_ts, now=NOW)
        self.assertEqual([a["kind"] for a in ev_queued_no_ts["sla_alerts"]], ["ci_pending_stale"])
        self.assertTrue(ev_queued_no_ts["needs_agent"])

        # 3. Freshly queued fork check uses checkSuite.createdAt (5m ago) rather than 8d-old pushed_at
        t_8d_ago = (NOW - timedelta(days=8)).isoformat().replace("+00:00", "Z")
        pr_fresh_queued = _make_pr(
            checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at=None, suite_created_at=t_5m_ago),
            pushed_at=t_8d_ago,
            reviews=[_review(state="APPROVED", body=marker_pass)],
        )
        ev_fresh = _evaluate_pr(pr_fresh_queued, now=NOW)
        self.assertEqual(ev_fresh["action"], "waiting_ci")
        self.assertEqual(ev_fresh["sla_alerts"], [])
        self.assertFalse(ev_fresh["needs_agent"])

    def test_product_pr_requires_maintainer_approval_even_if_ci_green(self):
        marker_wait = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        pr_waiting = _make_pr(
            from_fork=True,
            merge_state_status="CLEAN",
            reviews=[_review(state="COMMENTED", body=marker_wait)],
        )
        ev_waiting = _evaluate_pr(pr_waiting, now=NOW)
        self.assertEqual(ev_waiting["action"], "needs_maintainer")
        self.assertFalse(ev_waiting["needs_agent"])
        self.assertFalse(ev_waiting["merge_eligibility"]["eligible"])

        pr_approved = _make_pr(
            from_fork=True,
            merge_state_status="CLEAN",
            reviews=[
                _review(state="COMMENTED", body=marker_wait, submitted_at="2026-12-01T11:00:00Z"),
                _review(state="APPROVED", body="LGTM", submitted_at="2026-12-01T11:45:00Z"),
            ],
        )
        ev_approved = _evaluate_pr(pr_approved, now=NOW)
        self.assertEqual(ev_approved["action"], "needs_post_approval_finalize")
        self.assertTrue(ev_approved["needs_agent"])

    def test_final_review_requires_new_approval_after_needs_maintainer(self):
        cases = (
            ("2026-12-01T11:20:00Z", "2026-12-01T11:30:00Z", False),
            ("2026-12-01T11:30:00Z", "2026-12-01T11:30:00Z", False),
            ("", "2026-12-01T11:30:00Z", False),
            ("2026-12-01T11:45:00Z", "", False),
            ("2026-12-01T11:45:00Z", "2026-12-01T11:30:00Z", True),
        )
        for kind in ("bug", "product"):
            marker = f"<!-- xdial-review head={SHA_A} base=main kind={kind} verdict=needs_maintainer -->"
            for approved_at, escalated_at, authorized in cases:
                with self.subTest(kind=kind, approved_at=approved_at, escalated_at=escalated_at):
                    result = _evaluate_pr(
                        _make_pr(reviews=[
                            _review(state="APPROVED", submitted_at=approved_at),
                            _review(state="COMMENTED", body=marker, submitted_at=escalated_at),
                        ]),
                        now=NOW,
                    )
                    self.assertEqual(result["maintainer_approved_on_head"], authorized)
                    expected_action = "needs_post_approval_finalize" if authorized else "needs_maintainer"
                    self.assertEqual(result["action"], expected_action)
                    self.assertEqual(result["needs_agent"], authorized)
                    self.assertFalse(result["merge_eligibility"]["eligible"])

    def test_hold_label_and_unresolved_threads_and_non_main_base_block_merge(self):
        marker = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        ev_hold = _evaluate_pr(
            _make_pr(labels=["on-hold"], reviews=[_review(state="APPROVED", body=marker)]),
            now=NOW,
        )
        self.assertEqual(ev_hold["action"], "on_hold")
        self.assertFalse(ev_hold["needs_agent"])
        self.assertFalse(ev_hold["merge_eligibility"]["eligible"])

        ev_threads = _evaluate_pr(
            _make_pr(unresolved_threads=1, reviews=[_review(state="APPROVED", body=marker)]),
            now=NOW,
        )
        self.assertEqual(ev_threads["action"], "waiting_author")
        self.assertFalse(ev_threads["merge_eligibility"]["eligible"])

        marker_beta = f"<!-- xdial-review head={SHA_A} base=xdial-beta kind=bug verdict=pass -->"
        ev_beta = _evaluate_pr(
            _make_pr(base_ref="xdial-beta", reviews=[_review(state="APPROVED", body=marker_beta)]),
            now=NOW,
        )
        self.assertEqual(ev_beta["action"], "needs_maintainer")
        self.assertFalse(ev_beta["merge_eligibility"]["eligible"])

    def test_sla_alerts_trigger_after_48h_maintainer_and_7d_14d_author(self):
        t_49h_ago = (NOW - timedelta(hours=49)).isoformat().replace("+00:00", "Z")
        marker_maintainer = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        ev_maintainer = _evaluate_pr(
            _make_pr(reviews=[_review(state="COMMENTED", body=marker_maintainer, submitted_at=t_49h_ago)]),
            now=NOW,
        )
        self.assertEqual([a["kind"] for a in ev_maintainer["sla_alerts"]], ["maintainer_sla_48h"])
        self.assertTrue(ev_maintainer["needs_agent"])
        self.assertFalse(ev_maintainer["retryable"])

        t_8d_ago = (NOW - timedelta(days=8)).isoformat().replace("+00:00", "Z")
        marker_cr = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=changes_requested -->"
        ev_8d = _evaluate_pr(
            _make_pr(reviews=[_review(state="CHANGES_REQUESTED", body=marker_cr, submitted_at=t_8d_ago)]),
            now=NOW,
        )
        self.assertEqual([a["kind"] for a in ev_8d["sla_alerts"]], ["author_sla_7d"])
        self.assertTrue(ev_8d["needs_agent"])
        self.assertFalse(ev_8d["retryable"])

        t_15d_ago = (NOW - timedelta(days=15)).isoformat().replace("+00:00", "Z")
        ev_15d = _evaluate_pr(
            _make_pr(reviews=[_review(state="CHANGES_REQUESTED", body=marker_cr, submitted_at=t_15d_ago)]),
            now=NOW,
        )
        self.assertEqual([a["kind"] for a in ev_15d["sla_alerts"]], ["author_sla_14d"])
        self.assertTrue(ev_15d["needs_agent"])

    def test_obsolete_or_non_missing_action_required_run_does_not_block_running_ci(self):
        marker_pass = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        pr = _make_pr(
            number=65,
            author="BarneyZhaoooo",
            author_association="FIRST_TIME_CONTRIBUTOR",
            checks=_all_ci_checks(pending_job="Go (lint + vet + test)", started_at="2026-12-01T11:55:00Z"),
            reviews=[_review(state="APPROVED", body=marker_pass)],
        )
        ev = _evaluate_pr(
            pr,
            action_required_runs=[
                {"id": 45125351515, "name": "Claude PR Review", "created_at": "2026-11-23T06:37:26Z"}
            ],
            changed_files=["macos/Shared/LocalSOCKSShare.swift"],
            now=NOW,
        )
        self.assertEqual(ev["action"], "waiting_ci")
        self.assertFalse(ev["needs_agent"])
        self.assertEqual(ev["sla_alerts"], [])


def _make_mock_client(num_dispatches: int, session_id: str = "sess-72") -> tuple[cindy_script.DuplexClient, io.StringIO]:
    host_frames: list[dict] = [{"protocol": "cindy-script/1", "type": "start", "context": {}}]
    for i in range(1, num_dispatches + 1):
        host_frames.append(
            {
                "protocol": "cindy-script/1",
                "type": "call_result",
                "id": f"py-{i}",
                "ok": True,
                "result": {"target_session_id": session_id},
            }
        )
    reader = io.StringIO("\n".join(json.dumps(f) for f in host_frames) + "\n")
    writer = io.StringIO()
    return cindy_script.DuplexClient(reader=reader, writer=writer), writer


class WatchDispatcherTests(TestCase):
    def test_dedup_and_reuse_session_and_cleanup_closed(self):
        client, writer = _make_mock_client(2)

        item_v1 = _evaluate_pr(_make_pr(number=72), now=NOW)
        self.assertTrue(item_v1["needs_agent"])
        report_v1 = {"scanned_at": NOW.isoformat(), "prs": [item_v1]}

        with sqlite3.connect(":memory:") as db:
            r1 = watch.process_report(db, client, report_v1, ROOT)
            self.assertEqual(r1["dispatched"], [72])

            # Same fingerprint within cooldown is skipped (0 dispatch)
            r2 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=10)).isoformat(), "prs": [item_v1]},
                ROOT,
            )
            self.assertEqual(r2["dispatched"], [])
            self.assertEqual(r2["skipped"], 1)

            # New commit reuses the same session_id
            item_v2 = _evaluate_pr(_make_pr(number=72, head_sha=SHA_B), now=NOW)
            r3 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=12)).isoformat(), "prs": [item_v2]},
                ROOT,
            )
            self.assertEqual(r3["dispatched"], [72])

            # Closed PR is pruned without dispatching
            r4 = watch.process_report(db, client, {"scanned_at": NOW.isoformat(), "prs": []}, ROOT)
            self.assertEqual(r4["cleaned_closed"], [72])

        sent = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(sent), 2)
        self.assertEqual(sent[0]["params"]["title"], "XDial PR #72 审核")
        self.assertNotIn("target_session_id", sent[0]["params"])
        self.assertEqual(sent[1]["params"]["target_session_id"], "sess-72")

    def test_waiting_state_clears_fingerprint_and_resuming_redispatches_same_session(self):
        client, writer = _make_mock_client(3)
        item_review = _evaluate_pr(_make_pr(number=72), now=NOW)
        item_hold = _evaluate_pr(_make_pr(number=72, labels=["on-hold"]), now=NOW)

        with sqlite3.connect(":memory:") as db:
            r1 = watch.process_report(db, client, {"scanned_at": NOW.isoformat(), "prs": [item_review]}, ROOT)
            self.assertEqual(r1["dispatched"], [72])

            # Transition to waiting state (on-hold) clears actionable fingerprint while preserving session_id
            r2 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=2)).isoformat(), "prs": [item_hold]},
                ROOT,
            )
            self.assertEqual(r2["dispatched"], [])
            self.assertEqual(r2["skipped"], 1)

            # Removing on-hold returns to identical needs_review fingerprint -> must re-dispatch immediately!
            r3 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=5)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r3["dispatched"], [72])

            held_again = watch.process_report(
                db, client, {"scanned_at": (NOW + timedelta(minutes=7)).isoformat(), "prs": [item_hold]}, ROOT,
            )
            self.assertEqual(held_again["dispatched"], [])
            resumed_again = watch.process_report(
                db, client, {"scanned_at": (NOW + timedelta(minutes=8)).isoformat(), "prs": [item_review]}, ROOT,
            )
            self.assertEqual(resumed_again["dispatched"], [72])

        sent = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(sent), 3)
        self.assertEqual([frame["params"]["target_session_id"] for frame in sent[1:]], ["sess-72", "sess-72"])
        self.assertNotEqual(sent[1]["params"]["idempotency_key"], sent[2]["params"]["idempotency_key"])

    def test_delivery_retry_uses_same_key_even_when_scan_time_changes(self):
        client = mock.Mock(spec=cindy_script.DuplexClient)
        client.sessions_dispatch.side_effect = [
            {"target_session_id": "sess-72"},
            cindy_script.RpcError("TRANSPORT_CLOSED", "lost receipt"),
            {"target_session_id": "sess-72"},
        ]
        item_review = _evaluate_pr(_make_pr(number=72), now=NOW)
        item_hold = _evaluate_pr(_make_pr(number=72, labels=["on-hold"]), now=NOW)

        with sqlite3.connect(":memory:") as db:
            def process(item: dict, minutes: int) -> dict:
                report = {"scanned_at": (NOW + timedelta(minutes=minutes)).isoformat(), "prs": [item]}
                return watch.process_report(db, client, report, ROOT)

            self.assertEqual(process(item_review, 0)["dispatched"], [72])
            self.assertEqual(process(item_hold, 2)["dispatched"], [])
            with self.assertRaisesRegex(cindy_script.RpcError, "lost receipt"):
                process(item_review, 5)
            self.assertEqual(process(item_review, 7)["dispatched"], [72])

        failed_delivery, retried_delivery = client.sessions_dispatch.call_args_list[1:]
        self.assertEqual(failed_delivery.kwargs["idempotency_key"], retried_delivery.kwargs["idempotency_key"])

    def test_failed_retryable_dispatch_retries_with_cooldown_and_escalates_once(self):
        client, writer = _make_mock_client(4)
        item_review = _evaluate_pr(_make_pr(number=72), now=NOW)

        with sqlite3.connect(":memory:") as db:
            # Attempt 1
            r1 = watch.process_report(db, client, {"scanned_at": NOW.isoformat(), "prs": [item_review]}, ROOT)
            self.assertEqual(r1["dispatched"], [72])
            self.assertEqual(r1["retried"], [])

            # Inside 30m cooldown -> skipped
            r_cool = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=20)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r_cool["dispatched"], [])

            # Attempt 2 after 35m
            r2 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=35)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r2["dispatched"], [72])
            self.assertEqual(r2["retried"], [72])

            # Attempt 3 after another 35m
            r3 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=70)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r3["dispatched"], [72])
            self.assertEqual(r3["retried"], [72])

            # Still stuck after 3 attempts -> escalate once
            r4 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=105)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r4["dispatched"], [72])
            self.assertEqual(r4["escalated"], [72])

            # Already escalated -> never infinite-loops
            r5 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=180)).isoformat(), "prs": [item_review]},
                ROOT,
            )
            self.assertEqual(r5["dispatched"], [])

        sent = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(sent), 4)
        self.assertIn("重试派发 2/3", sent[1]["params"]["message"])
        self.assertIn("重试派发 3/3", sent[2]["params"]["message"])
        self.assertIn("异常升级", sent[3]["params"]["message"])

    def test_non_retryable_sla_reminder_is_not_re_dispatched_after_cooldown(self):
        client, _ = _make_mock_client(1)
        t_49h_ago = (NOW - timedelta(hours=49)).isoformat().replace("+00:00", "Z")
        marker_maintainer = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"
        item_sla = _evaluate_pr(
            _make_pr(number=65, reviews=[_review(state="COMMENTED", body=marker_maintainer, submitted_at=t_49h_ago)]),
            now=NOW,
        )
        self.assertTrue(item_sla["needs_agent"])
        self.assertFalse(item_sla["retryable"])

        with sqlite3.connect(":memory:") as db:
            r1 = watch.process_report(db, client, {"scanned_at": NOW.isoformat(), "prs": [item_sla]}, ROOT)
            self.assertEqual(r1["dispatched"], [65])
            r2 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(hours=2)).isoformat(), "prs": [item_sla]},
                ROOT,
            )
            self.assertEqual(r2["dispatched"], [])

    def test_sync_ops_checkout_fails_closed_when_fetch_fails(self):
        calls: list[list[str]] = []

        def fake_run(cmd: list[str], **kwargs):
            calls.append(cmd)
            return subprocess.CompletedProcess(cmd, returncode=128, stdout="", stderr="network error")

        with (
            mock.patch.object(subprocess, "check_output", return_value=""),
            mock.patch.object(subprocess, "run", side_effect=fake_run),
        ):
            with self.assertRaises(RuntimeError) as ctx:
                watch.sync_ops_checkout(Path("/tmp/fake-ops"))

        self.assertIn("refusing to run with stale rules", str(ctx.exception))
        self.assertEqual(len(calls), 3)
        self.assertTrue(all("fetch" in cmd for cmd in calls))
        self.assertTrue(all("+refs/heads/main:refs/remotes/origin/main" in cmd for cmd in calls))

    def test_sync_ops_checkout_updates_origin_main_ref_and_head(self):
        git_env = {
            "GIT_AUTHOR_NAME": "Test Bot",
            "GIT_AUTHOR_EMAIL": "test@example.com",
            "GIT_COMMITTER_NAME": "Test Bot",
            "GIT_COMMITTER_EMAIL": "test@example.com",
        }

        def run_git(cwd: Path, *args: str) -> str:
            proc = subprocess.run(
                ["git", "-c", "commit.gpgsign=false", *args],
                cwd=str(cwd),
                capture_output=True,
                text=True,
                check=True,
                env={**os.environ, **git_env},
            )
            return proc.stdout.strip()

        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            remote = root / "remote.git"
            seed = root / "seed"
            ops = root / "ops"
            remote.mkdir()
            seed.mkdir()

            run_git(remote, "init", "--bare", "-b", "main")
            run_git(seed, "init", "-b", "main")
            run_git(seed, "remote", "add", "origin", str(remote))

            (seed / "rule.txt").write_text("v1\n", encoding="utf-8")
            run_git(seed, "add", "rule.txt")
            run_git(seed, "commit", "-m", "v1")
            commit_v1 = run_git(seed, "rev-parse", "HEAD")
            run_git(seed, "push", "-q", "origin", "main")

            run_git(root, "clone", "-q", str(remote), str(ops))
            run_git(ops, "checkout", "-q", "--detach", "refs/remotes/origin/main")
            # Remove default fetch refspec so plain `git fetch origin main` only updates FETCH_HEAD.
            run_git(ops, "config", "--unset-all", "remote.origin.fetch")

            (seed / "rule.txt").write_text("v2\n", encoding="utf-8")
            run_git(seed, "add", "rule.txt")
            run_git(seed, "commit", "-m", "v2")
            commit_v2 = run_git(seed, "rev-parse", "HEAD")
            run_git(seed, "push", "-q", "origin", "main")

            self.assertEqual(run_git(ops, "rev-parse", "refs/remotes/origin/main"), commit_v1)
            self.assertEqual(run_git(ops, "rev-parse", "HEAD"), commit_v1)

            watch.sync_ops_checkout(ops)

            self.assertEqual(run_git(ops, "rev-parse", "refs/remotes/origin/main"), commit_v2)
            self.assertEqual(run_git(ops, "rev-parse", "HEAD"), commit_v2)
            self.assertEqual((ops / "rule.txt").read_text(encoding="utf-8"), "v2\n")

    def test_dispatch_prompt_includes_size_and_decision_briefing_requirements(self):
        item = _evaluate_pr(_make_pr(number=65), now=NOW)
        prompt = watch.build_dispatch_prompt(item, ROOT)
        self.assertIn('"additions": 42', prompt)
        self.assertIn('"deletions": 7', prompt)
        self.assertIn('"changed_files_count": 2', prompt)
        self.assertIn("4 段式决策简报", prompt)
        self.assertIn("公开仓卫生", prompt)
        self.assertIn("验证盲区", prompt)
        self.assertIn("最终审核", prompt)
        self.assertIn("aligned", prompt)
        self.assertIn("产品哲学", prompt)
        self.assertIn("新功能", prompt)
        self.assertIn('"verified_colleague": true', prompt)
        self.assertIn("纯方案文档", prompt)
        self.assertIn("核心网络行为", prompt)
        self.assertIn("不得降级", prompt)
        self.assertIn("--event REQUEST_CHANGES --kind", prompt)
        self.assertIn("不打扰仓库管理员", prompt)
        self.assertNotIn("即使 CI 尚未跑完", prompt)


class CommitBoundSecurityTests(TestCase):
    def test_fetch_commit_changed_files_binds_to_immutable_compare_and_detects_truncation(self):
        captured: list[list[str]] = []

        def fake_run_gh(args: list[str], timeout: int = 90) -> str:
            captured.append(args)
            return json.dumps(
                {
                    "status": "ahead",
                    "behind_by": 0,
                    "files": [
                        {"filename": "docs/old.txt", "previous_filename": "Makefile"},
                        {"filename": "core/config/generator.go"},
                    ],
                }
            )

        with mock.patch.object(scan, "run_gh", side_effect=fake_run_gh):
            paths, truncated = scan.fetch_commit_changed_files(
                "xindong/XDial",
                base_sha=BASE_SHA,
                head_sha=SHA_A,
                expected_count=2,
            )

        self.assertFalse(truncated)
        self.assertIn("Makefile", paths)
        self.assertIn("docs/old.txt", paths)
        self.assertTrue(any(f"compare/{BASE_SHA}...{SHA_A}" in arg for arg in captured[0]))

        # 300+ files hits GitHub compare cap -> fails closed as truncated
        big_files = [{"filename": f"file_{i}.go"} for i in range(scan.COMPARE_FILES_LIMIT)]
        with mock.patch.object(
            scan,
            "run_gh",
            return_value=json.dumps({"status": "ahead", "behind_by": 0, "files": big_files}),
        ):
            _, truncated_big = scan.fetch_commit_changed_files(
                "xindong/XDial",
                base_sha=BASE_SHA,
                head_sha=SHA_A,
            )
        self.assertTrue(truncated_big)

    def test_fetch_base_behind_by_reports_ancestry_or_fails_closed(self):
        with mock.patch.object(
            scan,
            "run_gh",
            return_value=json.dumps({"status": "ahead", "behind_by": 0}),
        ):
            self.assertEqual(scan.fetch_base_behind_by("xindong/XDial", base_sha=BASE_SHA, head_sha=SHA_A), 0)

        with mock.patch.object(
            scan,
            "run_gh",
            return_value=json.dumps({"status": "diverged", "behind_by": 4}),
        ):
            self.assertEqual(scan.fetch_base_behind_by("xindong/XDial", base_sha=BASE_SHA, head_sha=SHA_A), 4)

        with mock.patch.object(scan, "run_gh", side_effect=scan.CommandError("boom")):
            self.assertIsNone(scan.fetch_base_behind_by("xindong/XDial", base_sha=BASE_SHA, head_sha=SHA_A))

    def test_sensitive_ci_rechecks_admin_membership_and_reviews_even_when_head_unchanged(self):
        args = scan.build_parser().parse_args([
            "--reviewer", "review-bot", "approve-fork-ci", "72", SHA_A, "--force-maintainer-approved",
        ])
        approval = _review(author="alice", state="APPROVED")
        objection = _review(author="bob", state="CHANGES_REQUESTED")
        admins = {"alice", "bob"}
        for reviews, current_admins, allowed in [
            ([approval], {"bob"}, False),
            ([{**approval, "state": "DISMISSED"}], admins, False),
            ([approval, objection], admins, False),
            ([approval], admins, True),
        ]:
            with (
                self.subTest(reviews=reviews, current_admins=current_admins),
                mock.patch.object(scan, "load_local_config", return_value={}),
                mock.patch.object(scan, "fetch_single_pr", side_effect=[
                    _make_pr(reviews=[approval]), _make_pr(reviews=reviews),
                ]),
                mock.patch.object(scan, "fetch_maintainers", side_effect=[admins, current_admins]) as lookup,
                mock.patch.object(scan, "fetch_commit_changed_files", return_value=(["scripts/build.sh"], False)),
                mock.patch.object(scan, "fetch_action_required_runs", return_value={
                    SHA_A: [{"head_sha": SHA_A, "id": 23}],
                }),
                mock.patch.object(scan, "run_gh") as run,
                mock.patch.object(sys, "stdout", io.StringIO()),
            ):
                if allowed:
                    scan.cmd_approve_fork_ci(args)
                    run.assert_called_once()
                else:
                    with self.assertRaisesRegex(scan.CommandError, "sensitive CI"):
                        scan.cmd_approve_fork_ci(args)
                    run.assert_not_called()
                self.assertEqual(lookup.call_count, 2)

    def test_cmd_approve_fork_ci_aborts_if_pr_head_changes_during_validation(self):
        pr_v1 = _make_pr(number=88, author="alice", author_association="MEMBER", head_sha=SHA_A)
        pr_v2 = _make_pr(number=88, author="alice", author_association="MEMBER", head_sha=SHA_B)
        args = argparse.Namespace(
            repo="xindong/XDial",
            config=None,
            pr_number=88,
            head_sha=SHA_A,
            force_maintainer_approved=False,
            delegated_decision=False,
            dry_run=False,
        )
        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_single_pr", side_effect=[pr_v1, pr_v2]),
            mock.patch.object(
                scan,
                "fetch_commit_changed_files",
                return_value=(["core/config/generator.go"], False),
            ),
            mock.patch.object(scan, "fetch_action_required_runs") as mock_runs,
        ):
            with self.assertRaises(scan.CommandError) as ctx:
                scan.cmd_approve_fork_ci(args)
        self.assertIn("head changed during validation", str(ctx.exception))
        mock_runs.assert_not_called()

    def test_cmd_approve_fork_ci_rechecks_admin_approval_after_revocation(self):
        sensitive = ["core/config/generator.go"]
        approved = _make_pr(
            number=89, author="alice", author_association="NONE", head_sha=SHA_A,
            reviews=[_review(author="admin1", state="APPROVED", submitted_at="2026-12-01T11:30:00Z")],
        )
        revoked = _make_pr(
            number=89, author="alice", author_association="NONE", head_sha=SHA_A,
            reviews=[
                _review(author="admin1", state="APPROVED", submitted_at="2026-12-01T11:30:00Z"),
                _review(author="admin1", state="CHANGES_REQUESTED", submitted_at="2026-12-01T11:40:00Z"),
            ],
        )
        args = argparse.Namespace(
            repo="xindong/XDial", config=None, pr_number=89, head_sha=SHA_A,
            force_maintainer_approved=True, delegated_decision=False, dry_run=False, reviewer="review-bot",
        )

        def run(second_pr):
            with (
                mock.patch.object(scan, "load_local_config", return_value={}),
                mock.patch.object(scan, "fetch_single_pr", side_effect=[approved, second_pr]),
                mock.patch.object(scan, "fetch_maintainers", return_value={"admin1"}),
                mock.patch.object(scan, "fetch_commit_changed_files", return_value=(sensitive, False)),
                mock.patch.object(scan, "classify_fork_ci_safety", return_value=(False, ["sensitive"])),
                mock.patch.object(scan, "fetch_action_required_runs", return_value={SHA_A: [
                    {"id": 5, "name": "CI", "head_sha": SHA_A},
                ]}) as mock_runs,
                mock.patch.object(scan, "run_gh") as gh,
            ):
                return scan.cmd_approve_fork_ci(args), mock_runs, gh

        with self.assertRaisesRegex(scan.CommandError, "sensitive CI requires explicit repository admin approval"):
            run(revoked)
        # Control: approval still standing -> the workflow run is approved.
        code, _, gh = run(approved)
        self.assertEqual(code, 0)
        gh.assert_called_once()


class UpgradedWorkflowContractTests(TestCase):
    def test_author_display_resolves_local_aliases_and_org_membership(self):
        pr_member = _make_pr(author="AliceDev", author_association="MEMBER")
        ev_aliased = _evaluate_pr(
            pr_member,
            author_aliases={"alicedev": "爱丽丝"},
            now=NOW,
        )
        self.assertEqual(ev_aliased["author_alias"], "爱丽丝")
        self.assertEqual(ev_aliased["author_display"], "爱丽丝 (@AliceDev, MEMBER)")
        self.assertTrue(ev_aliased["is_org_member"])

        ev_unaliased = _evaluate_pr(pr_member, now=NOW)
        self.assertIsNone(ev_unaliased["author_alias"])
        self.assertIn("组织成员 MEMBER", ev_unaliased["author_display"])

        pr_ext = _make_pr(author="stranger", author_association="NONE")
        ev_ext = _evaluate_pr(pr_ext, external_pr_policy="review", now=NOW)
        self.assertFalse(ev_ext["is_org_member"])
        self.assertIn("外部账号 NONE", ev_ext["author_display"])

    def test_non_org_external_fork_policy_hold_close_and_opt_in_resume(self):
        pr_ext = _make_pr(
            number=90,
            author="outsider",
            author_association="FIRST_TIME_CONTRIBUTOR",
            from_fork=True,
        )

        # Default hold policy -> zero-token external action, no LLM dispatch
        ev_hold = _evaluate_pr(pr_ext, now=NOW)
        self.assertEqual(ev_hold["action"], "external_pr_hold")
        self.assertFalse(ev_hold["needs_agent"])
        self.assertTrue(ev_hold["needs_external_action"])

        # Close policy -> zero-token external close
        ev_close = _evaluate_pr(pr_ext, external_pr_policy="close", now=NOW)
        self.assertEqual(ev_close["action"], "external_pr_close")
        self.assertFalse(ev_close["needs_agent"])
        self.assertTrue(ev_close["needs_external_action"])

        # Trusted fork author bypasses external hold
        ev_trusted = _evaluate_pr(pr_ext, trusted_fork_authors={"outsider"}, now=NOW)
        self.assertEqual(ev_trusted["action"], "needs_review")
        self.assertTrue(ev_trusted["needs_agent"])
        self.assertFalse(ev_trusted["needs_external_action"])

        # Once hold has been applied (review:external + on-hold), PR stays silently on_hold
        # even when stale action_required fork CI runs exist (>30m old).
        t_2h_ago = (NOW - timedelta(hours=2)).isoformat().replace("+00:00", "Z")
        stale_action_req = [{"id": 777, "name": "CI", "created_at": t_2h_ago}]
        pr_ext_no_checks = _make_pr(
            number=90,
            author="outsider",
            author_association="FIRST_TIME_CONTRIBUTOR",
            from_fork=True,
            checks=[],
        )
        ev_hold_with_stale_ci = _evaluate_pr(
            pr_ext_no_checks,
            action_required_runs=stale_action_req,
            now=NOW,
        )
        self.assertEqual(ev_hold_with_stale_ci["action"], "external_pr_hold")
        self.assertEqual(ev_hold_with_stale_ci["sla_alerts"], [])
        self.assertFalse(ev_hold_with_stale_ci["needs_agent"])

        pr_held = _make_pr(
            number=90,
            author="outsider",
            author_association="FIRST_TIME_CONTRIBUTOR",
            from_fork=True,
            labels=["review:external", "on-hold"],
            checks=[],
        )
        ev_held = _evaluate_pr(
            pr_held,
            action_required_runs=stale_action_req,
            now=NOW,
        )
        self.assertEqual(ev_held["action"], "on_hold")
        self.assertEqual(ev_held["sla_alerts"], [])
        self.assertFalse(ev_held["needs_agent"])
        self.assertFalse(ev_held["needs_external_action"])

        # If a maintainer manually removes on-hold while review:external stays, it enters normal review
        pr_resumed = _make_pr(
            number=90,
            author="outsider",
            author_association="FIRST_TIME_CONTRIBUTOR",
            from_fork=True,
            labels=["review:external"],
        )
        ev_resumed = _evaluate_pr(pr_resumed, now=NOW)
        self.assertEqual(ev_resumed["action"], "needs_review")
        self.assertTrue(ev_resumed["needs_agent"])

    def test_watch_handles_external_pr_at_zero_tokens_without_session_dispatch(self):
        client, writer = _make_mock_client(0)
        ext_item = _evaluate_pr(
            _make_pr(number=90, author="outsider", author_association="NONE", from_fork=True),
            external_pr_policy="hold",
            now=NOW,
        )
        handled_calls: list[tuple[int, str, str]] = []

        def fake_ext(ops_dir: Path, number: int, head_sha: str, mode: str) -> dict:
            handled_calls.append((number, head_sha, mode))
            return {"ok": True}

        with sqlite3.connect(":memory:") as db:
            res = watch.process_report(
                db,
                client,
                {"scanned_at": NOW.isoformat(), "prs": [ext_item]},
                ROOT,
                external_handler=fake_ext,
            )
        self.assertEqual(res["external_handled"], [90])
        self.assertEqual(res["dispatched"], [])
        self.assertEqual(handled_calls, [(90, SHA_A, "hold")])
        self.assertEqual(writer.getvalue().strip(), "")

    def test_mergeable_unknown_churn_does_not_retrigger_needs_maintainer_sla_or_false_block(self):
        t_49h_ago = (NOW - timedelta(hours=49)).isoformat().replace("+00:00", "Z")
        marker_maintainer = f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->"

        ev_unknown = _evaluate_pr(
            _make_pr(
                number=83,
                mergeable="UNKNOWN",
                merge_state_status="UNKNOWN",
                reviews=[_review(state="COMMENTED", body=marker_maintainer, submitted_at=t_49h_ago)],
            ),
            author_aliases={"colleague": "小明"},
            now=NOW,
        )
        ev_mergeable = _evaluate_pr(
            _make_pr(
                number=83,
                mergeable="MERGEABLE",
                merge_state_status="BLOCKED",
                reviews=[_review(state="COMMENTED", body=marker_maintainer, submitted_at=t_49h_ago)],
            ),
            author_aliases={"colleague": "小明"},
            now=NOW + timedelta(minutes=5),
        )
        self.assertEqual(ev_unknown["fingerprint"], ev_mergeable["fingerprint"])
        self.assertFalse(ev_unknown["base_needs_agent"])

        # Sibling PR also waiting on a maintainer is surfaced in lightweight SLA prompt
        sibling = _evaluate_pr(
            _make_pr(
                number=92,
                reviews=[_review(state="COMMENTED", body=marker_maintainer, submitted_at=NOW.isoformat().replace("+00:00", "Z"))],
            ),
            author_aliases={"colleague": "小明"},
            now=NOW,
        )

        client, writer = _make_mock_client(1, session_id="sess-83")
        with sqlite3.connect(":memory:") as db:
            r1 = watch.process_report(
                db,
                client,
                {"scanned_at": NOW.isoformat(), "prs": [ev_unknown, sibling]},
                ROOT,
            )
            self.assertEqual(r1["dispatched"], [83])
            self.assertEqual(r1["sla_reminded"], [83])

            # 5 minutes later, mergeable flips + even if fingerprint were forced different,
            # sent_sla_alerts still prevents any second 48h reminder for the same head_sha.
            mutated = dict(ev_mergeable, fingerprint="forced-diff-fp")
            r2 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=5)).isoformat(), "prs": [mutated, sibling]},
                ROOT,
            )
            self.assertEqual(r2["dispatched"], [])
            self.assertEqual(r2["sla_reminded"], [])

            # Closing PR #83 cleans up both pr_sessions and sent_sla_alerts
            r3 = watch.process_report(
                db,
                client,
                {"scanned_at": (NOW + timedelta(minutes=10)).isoformat(), "prs": [sibling]},
                ROOT,
            )
            self.assertEqual(r3["cleaned_closed"], [83])
            remaining_sla = db.execute("SELECT * FROM sent_sla_alerts WHERE number = 83").fetchall()
            self.assertEqual(remaining_sla, [])

        sent = [json.loads(line) for line in writer.getvalue().splitlines() if line.strip()]
        self.assertEqual(len(sent), 1)
        msg = sent[0]["params"]["message"]
        self.assertIn("一次性 SLA 提醒", msg)
        self.assertIn("小明 (@colleague, MEMBER)", msg)
        self.assertIn("不要调用 `schedule_notify_current_run`", msg)
        self.assertIn('"number": 92', msg)
        self.assertNotIn("idempotency_key", sent[0]["params"])

        # Transient mergeable=UNKNOWN on an otherwise ready bug PR waits quietly instead of blocked_merge_gate
        marker_pass = f"<!-- xdial-review head={SHA_A} base=main kind=bug verdict=pass -->"
        ev_wait_mergeable = _evaluate_pr(
            _make_pr(
                mergeable="UNKNOWN",
                merge_state_status="UNKNOWN",
                reviews=[_review(state="APPROVED", body=marker_pass)],
            ),
            now=NOW,
        )
        self.assertEqual(ev_wait_mergeable["action"], "waiting_mergeable")
        self.assertFalse(ev_wait_mergeable["needs_agent"])

    def test_normal_dispatch_includes_unsent_sla_instructions_only_once(self):
        item = dict(
            _evaluate_pr(_make_pr(number=83), now=NOW),
            action="blocked_ci_failed",
            needs_agent=True,
            base_needs_agent=True,
            sla_alerts=[{"kind": "author_sla_14d", "age_hours": 360}],
        )
        client, writer = _make_mock_client(2, session_id="sess-83")
        with sqlite3.connect(":memory:") as db:
            first = watch.process_report(db, client, {"prs": [item]}, ROOT)
            self.assertEqual(first["dispatched"], [83])
            self.assertEqual(watch._get_sent_sla_kinds(db, 83, SHA_A), {"author_sla_14d"})

            changed_item = dict(item, fingerprint="changed-action-fingerprint")
            second = watch.process_report(db, client, {"prs": [changed_item]}, ROOT)
            self.assertEqual(second["dispatched"], [83])

        first_message, second_message = [
            json.loads(line)["params"]["message"] for line in writer.getvalue().splitlines()
        ]
        self.assertIn("blocked_ci_failed", first_message)
        self.assertIn("请仓库管理员决定继续等待还是关闭", first_message)
        self.assertNotIn("author_sla_14d", second_message)

    def test_post_review_validates_newlines_markers_product_guard_and_syncs_labels(self):
        # Reject double-escaped literal \n with no real newlines
        with self.assertRaises(ValueError):
            scan.build_review_body_with_marker(
                "line1\\nline2",
                head_sha=SHA_A,
                base_ref="main",
                kind="product",
                verdict="needs_maintainer",
            )

        # Strips duplicate trailing marker and appends exact verified marker
        assembled = scan.build_review_body_with_marker(
            f"初审完成。\n\n<!-- xdial-review head={SHA_B} base=main kind=bug verdict=pass -->\n",
            head_sha=SHA_A,
            base_ref="main",
            kind="product",
            verdict="needs_maintainer",
        )
        lines = [line for line in assembled.splitlines() if line.strip()]
        self.assertEqual(len(lines), 2)
        self.assertEqual(
            lines[-1],
            f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=needs_maintainer -->",
        )

        # Product APPROVE without --maintainer-confirmed is rejected before touching GitHub
        args_unconfirmed = argparse.Namespace(
            repo="xindong/XDial",
            pr_number=83,
            head_sha=SHA_A,
            event="APPROVE",
            kind="product",
            verdict="pass",
            body="批准合入",
            body_file=None,
            maintainer_confirmed=False,
            delegated_decision=False,
            sync_labels=True,
            dry_run=False,
        )
        with self.assertRaises(scan.CommandError) as ctx:
            scan.cmd_post_review(args_unconfirmed)
        self.assertIn("--maintainer-confirmed", str(ctx.exception))

        # Product APPROVE with --maintainer-confirmed posts JSON via stdin and syncs review:* labels only
        gh_calls: list[tuple[list[str], str | None]] = []

        def fake_run_gh(cmd: list[str], timeout: int = 90, *, stdin_text: str | None = None) -> str:
            gh_calls.append((cmd, stdin_text))
            if "pulls/83/reviews" in " ".join(cmd):
                return json.dumps({"id": 999, "html_url": "https://github.com/xindong/XDial/pull/83#r999"})
            if "repos/xindong/XDial/labels?per_page=100" in " ".join(cmd):
                return "review:product\nreview:approved\nreview:needs-maintainer\non-hold\n"
            return "{}"

        pr_live = _make_pr(
            number=83, head_sha=SHA_A, labels=["review:product", "review:needs-maintainer", "custom"],
            reviews=[_review(author="alice", state="APPROVED")],
        )
        args_confirmed = argparse.Namespace(
            config=None, reviewer="review-bot",
            repo="xindong/XDial",
            pr_number=83,
            head_sha=SHA_A,
            event="APPROVE",
            kind="product",
            verdict="pass",
            body="仓库管理员已确认批准。\n\n认可点：边界清晰。",
            body_file=None,
            maintainer_confirmed=True,
            delegated_decision=False,
            sync_labels=True,
            dry_run=False,
        )
        stdout_buf = io.StringIO()
        with (
            mock.patch.object(scan, "fetch_single_pr", return_value=pr_live),
            mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "run_gh", side_effect=fake_run_gh),
            mock.patch.object(sys, "stdout", stdout_buf),
        ):
            rc = scan.cmd_post_review(args_confirmed)
        self.assertEqual(rc, 0)
        receipt = json.loads(stdout_buf.getvalue())
        self.assertEqual(receipt["labels"], {"added": ["review:approved"], "removed": ["review:needs-maintainer"]})
        review_payload = json.loads(gh_calls[0][1])
        self.assertEqual(review_payload["commit_id"], SHA_A)
        self.assertEqual(review_payload["event"], "APPROVE")
        self.assertTrue(
            review_payload["body"].endswith(
                f"<!-- xdial-review head={SHA_A} base=main kind=product verdict=pass -->"
            )
        )

    def test_post_review_retries_label_sync_without_reposting_review(self):
        args = argparse.Namespace(
            repo="xindong/XDial", pr_number=83, head_sha=SHA_A, event="COMMENT",
            kind="product", verdict="needs_maintainer", body="请仓库管理员确认。", body_file=None,
            maintainer_confirmed=False, delegated_decision=False, sync_labels=True, dry_run=False,
        )
        pr_live = _make_pr(number=83, head_sha=SHA_A)
        reviews = pr_live["reviews"]["nodes"]
        labels_result = {"added": ["review:product", "review:needs-maintainer"], "removed": []}

        def publish_review(cmd, *, stdin_text):
            payload = json.loads(stdin_text)
            reviews.append(dict(_review(body=payload["body"]), viewerDidAuthor=True, fullDatabaseId="999"))
            return json.dumps({"id": 999})

        stdout_buf = io.StringIO()
        with (
            mock.patch.object(scan, "fetch_single_pr", return_value=pr_live),
            mock.patch.object(scan, "run_gh", side_effect=publish_review) as publish,
            mock.patch.object(scan, "sync_pr_labels", side_effect=[scan.CommandError("temporary error"), labels_result]) as sync,
            mock.patch.object(sys, "stdout", stdout_buf),
        ):
            with self.assertRaisesRegex(scan.CommandError, "temporary error"):
                scan.cmd_post_review(args)
            self.assertEqual(scan.cmd_post_review(args), 0)

        publish.assert_called_once()
        self.assertEqual(sync.call_count, 2)
        self.assertEqual(json.loads(stdout_buf.getvalue())["review_id"], 999)

    def test_handle_external_is_idempotent_and_refuses_internal_members(self):
        pr_member = _make_pr(number=83, author="colleague", author_association="MEMBER", from_fork=True)
        args = argparse.Namespace(
            repo="xindong/XDial",
            reviewer="review-bot",
            config=None,
            pr_number=83,
            head_sha=SHA_A,
            mode="hold",
            dry_run=False,
        )
        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr_member),
        ):
            with self.assertRaises(scan.CommandError):
                scan.cmd_handle_external(args)

        # External PR in hold mode posts notice once and applies review:external + on-hold
        pr_ext = _make_pr(number=90, author="outsider", author_association="NONE", from_fork=True)
        gh_calls: list[tuple[list[str], str | None]] = []

        def fake_run_gh(cmd: list[str], timeout: int = 90, *, stdin_text: str | None = None) -> str:
            gh_calls.append((cmd, stdin_text))
            if "repos/xindong/XDial/labels?per_page=100" in " ".join(cmd):
                return "review:external\non-hold\n"
            return "{}"

        stdout_buf = io.StringIO()
        args_ext = argparse.Namespace(
            repo="xindong/XDial",
            reviewer="review-bot",
            config=None,
            pr_number=90,
            head_sha=SHA_A,
            mode="hold",
            dry_run=False,
        )
        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr_ext),
            mock.patch.object(scan, "run_gh", side_effect=fake_run_gh),
            mock.patch.object(sys, "stdout", stdout_buf),
        ):
            rc = scan.cmd_handle_external(args_ext)
        self.assertEqual(rc, 0)
        receipt = json.loads(stdout_buf.getvalue())
        self.assertTrue(receipt["commented"])
        self.assertFalse(receipt["closed"])
        self.assertEqual(receipt["labels"], {"added": ["on-hold", "review:external"], "removed": []})
        self.assertIn(scan.EXTERNAL_NOTICE_MARKER, json.loads(gh_calls[0][1])["body"])

    def test_external_close_failure_stays_eligible_without_reposting_notice(self):
        pr_live = _make_pr(number=90, author="outsider", author_association="NONE", from_fork=True)
        args = argparse.Namespace(
            repo="xindong/XDial", reviewer="review-bot", config=None, pr_number=90,
            head_sha=SHA_A, mode="close", dry_run=False,
        )
        gh_writes = []

        def apply_write(cmd, *, stdin_text):
            endpoint = cmd[5]
            gh_writes.append(endpoint)
            if endpoint.endswith("/comments"):
                pr_live["comments"]["nodes"].append(json.loads(stdin_text))
            elif endpoint.endswith("/labels"):
                pr_live["labels"]["nodes"].extend({"name": name} for name in json.loads(stdin_text)["labels"])
            elif gh_writes.count(endpoint) == 1:
                raise scan.CommandError("temporary close failure")
            else:
                pr_live["state"] = "CLOSED"
            return "{}"

        with (
            mock.patch.object(scan, "load_local_config", return_value={}),
            mock.patch.object(scan, "fetch_maintainers", return_value={"alice"}),
            mock.patch.object(scan, "fetch_single_pr", return_value=pr_live),
            mock.patch.object(scan, "ensure_labels_exist"),
            mock.patch.object(scan, "run_gh", side_effect=apply_write),
            mock.patch.object(sys, "stdout", io.StringIO()),
        ):
            with self.assertRaisesRegex(scan.CommandError, "temporary close failure"):
                scan.cmd_handle_external(args)
            evaluated = _evaluate_pr(pr_live, external_pr_policy="close", now=NOW)
            self.assertEqual(evaluated["action"], "external_pr_close")
            self.assertFalse(evaluated["needs_agent"])
            self.assertEqual(scan.cmd_handle_external(args), 0)

        self.assertEqual(pr_live["state"], "CLOSED")
        self.assertEqual([endpoint.split("/")[-1] for endpoint in gh_writes], ["comments", "labels", "90", "90"])


if __name__ == "__main__":
    unittest_main()
