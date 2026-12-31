#!/usr/bin/env python3
"""Write cases.json: the read sample's true omissions. cases.py <candidates.json> <cases.json>

Read by hand from the commit messages and file lists alone, before codemap ran
on any of them. A candidate counts when its fix says the earlier change should
have reached a file it did not. Left out: new features and refactors that only
build on the change, unrelated bugs, wrong links, added tests, and fixes whose
omission was in a file the change did touch.

  broke    the change broke, or made wrong, the file it left alone
  sibling  the same edit was needed there too
"""
import json
import sys

OMISSIONS = {
    "c011": ("sibling", ["sway-core/src/type_system/mod.rs"]),
    "c019": ("sibling", ["packages/cli/src/native-hook-fast.ts", "packages/pi-extension/src/index.ts"]),
    "c033": ("sibling", ["internal/agent/compaction/compactor.go", "internal/agent/compaction/overflow.go"]),
    "c052": ("broke", ["examples/codeup_ci/post_review.py"]),
    "c055": ("broke", ["lib/ansible/utils/vars.py"]),
    "c101": ("sibling", ["crates/uv-pep508/src/verbatim_url.rs"]),
    "c107": ("sibling", ["crates/uv/src/commands/mod.rs", "crates/uv/src/commands/project/run.rs"]),
    "c150": ("broke", ["backend/packages/harness/deerflow/community/boxlite/box.py", "backend/packages/harness/deerflow/community/e2b_sandbox/e2b_sandbox.py"]),
    "c163": ("broke", ["backend/packages/harness/deerflow/agents/middlewares/token_usage_middleware.py"]),
    "c215": ("sibling", ["src/resolution/import-resolver.ts", "src/resolution/name-matcher.ts"]),
    "c256": ("sibling", ["lib/ws.c"]),
    "c378": ("sibling", ["runtime/js/90_deno_ns.js"]),
    "c397": ("sibling", ["django/contrib/postgres/constraints.py"]),
    "c431": ("sibling", ["eth/tracers/api.go"]),
    "c436": ("sibling", ["ethclient/ethclient.go", "ethclient/gen_simulate_call_result.go"]),
    "c459": ("sibling", ["src/specify_cli/_invocation_style.py"]),
    "c460": ("sibling", ["src/specify_cli/extensions/command_info.py", "src/specify_cli/extensions/command_search.py"]),
    "c474": ("sibling", ["modules/doctor/dbconsistency.go"]),
    "c481": ("sibling", ["src/runtime/trace.go"]),
    "c484": ("sibling", ["src/js/reverselookup-worker.js"]),
    "c534": ("broke", ["tests/test_memory_handler_native_ops.py"]),
    "c555": ("sibling", ["pkg/gui/context/list_renderer_test.go"]),
    "c561": ("broke", ["test/unit/attributes.js"]),
    "c563": ("sibling", ["keras/src/saving/saving_api.py"]),
    "c612": ("broke", ["tools/cordova/builder.js"]),
    "c613": ("broke", ["packages/playwright-core/src/server/chromium/crServiceWorker.ts", "packages/playwright-core/src/server/frames.ts", "packages/playwright-core/src/server/recorder/recorderApp.ts"]),
    "c632": ("sibling", ["internal/streamingcoord/server/broadcaster/broadcast_scheduler.go"]),
    "c642": ("sibling", ["libnetwork/netutils/utils_freebsd.go", "libnetwork/netutils/utils_windows.go"]),
    "c651": ("broke", ["scripts/lib/real-hopper-boundaries.mjs", "scripts/lib/real-hopper-exhaustive-search.mjs", "scripts/lib/real-hopper-semantic.mjs"]),
    "c667": ("broke", ["server/cmd/multica/cmd_squad.go"]),
    "c709": ("sibling", ["packages/microservices/server/server.ts"]),
    "c719": ("sibling", ["codex-rs/mcp-server/src/codex_tool_config.rs"]),
    "c836": ("sibling", ["pkg/specgen/generate/container.go"]),
    "c838": ("sibling", ["libpod/runtime_ctr.go"]),
    "c850": ("broke", ["v2/crates/ruview-auth/src/lib.rs"]),
    "c852": ("broke", ["firmware/esp32-csi-node/main/edge_processing.c"]),
    "c863": ("sibling", ["seaweed-volume/src/storage/disk_location.rs"]),
    "c873": ("sibling", ["crates/engine/src/cmd/eraser_cmds.rs"]),
    "c907": ("sibling", ["tailcfg/tailcfg.go"]),
    "c913": ("sibling", ["types/key/control.go"]),
    "c953": ("sibling", ["crates/warp_tui/src/ui.rs"]),
    "c958": ("broke", ["packages/astro/src/content/config.ts"]),
}

by_id = {c["id"]: c for c in json.load(open(sys.argv[1]))["cases"]}
cases = []
for cid, (kind, target) in sorted(OMISSIONS.items()):
    c = by_id[cid]
    assert set(target) <= set(c["missed"]), (cid, set(target) - set(c["missed"]))
    cases.append({"id": cid, "repo": c["repo"], "change": c["change"], "fix": c["fix"], "kind": kind, "missed": target,
                  "changed": len(c["changed"])})
with open(sys.argv[2], "w") as f:
    json.dump({"schema": "codemap.missed-files.cases/v1", "read": 130, "cases": cases}, f, indent=1)
    f.write("\n")
print(len(cases), "cases,", len({c["repo"] for c in cases}), "repositories")
