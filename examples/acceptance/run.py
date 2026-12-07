#!/usr/bin/env python3
"""Exercise the Tapir assistant over HTTP and the saved project with tapir run."""

import argparse
from contextlib import contextmanager, ExitStack
import json
import os
import re
from pathlib import Path
from queue import Empty, Queue
import shutil
import subprocess
import threading
import urllib.error
import urllib.request

EXAMPLES = Path(__file__).resolve().parents[1]
SUITE = "Напиши тесты для ручки GET /rooms/"
SINGLE = "Сделай проверку получения несуществующего номера"
SELECTED_ID = "Проверь получение несуществующего номера по ID."
PRODUCT = "Проверь цену после отклонённого обновления товара."
URL_ENV = "TAPIR_DEMO_BASE_URL"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


@contextmanager
def serve(command, log, env=None):
    with log.open("w") as stderr:
        with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=stderr, text=True, env=env) as process:
            try:
                lines = Queue()
                threading.Thread(target=lambda: lines.put(process.stdout.readline()), daemon=True).start()
                try:
                    url = lines.get(timeout=15).strip()
                except Empty as error:
                    raise RuntimeError(f"Server readiness timed out. See {log}") from error
                require(url.startswith("http://127.0.0.1:"), f"Server startup failed. See {log}")
                yield url
            finally:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


def call(url, method, path, body=None, status=200):
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(url + path, data=data, method=method,
                                     headers={"Content-Type": "application/json"})
    try:
        response = urllib.request.urlopen(request, timeout=315)
    except urllib.error.HTTPError as error:
        response = error
    with response:
        payload = response.read()
        require(response.status == status, f"{method} {path}: expected HTTP {status}, got {response.status}: {payload[:800]!r}")
    return json.loads(payload) if payload else None


def chat(url, revision, message, group, **extra):
    return call(url, "POST", "/v1/chat", {"message": message, "baseRevision": revision, "group": group, **extra})


def action(result, name):
    return [case for case in result["cases"] if case["action"] == name]


def one(items, label):
    require(len(items) == 1, f"Expected exactly one {label}, got {items!r}")
    return items[0]


def save(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def pair(workspace):
    return tuple((workspace / name).read_bytes() for name in ("tapir.json", "tapir.rules.json"))


def cli(tapir, workspace, url, report_file, defective):
    completed = subprocess.run(
        [tapir, "run", "--report", str(report_file), str(workspace / "tapir.json")],
        env={**os.environ, URL_ENV: url},
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=45,
    )
    report_file.with_suffix(".log").write_text(completed.stdout, encoding="utf-8")
    require(completed.returncode == int(defective),
            f"tapir run returned {completed.returncode}. See {report_file.with_suffix('.log')}")
    result = json.loads(report_file.read_bytes())
    require(result["status"] == ("failed" if defective else "passed"), f"Unexpected run status in {report_file}")
    return result


def compare(url, result, workspace, folder, scenario, fixture):
    original = pair(workspace)
    revision = result["baseRevision"]
    proposal = "/v1/proposals/" + result["proposalId"]
    require(result.get("diff"), "Proposal diff is empty")
    (folder / "proposal.diff").write_text(result["diff"], encoding="utf-8")
    snapshots = call(url, "GET", proposal)
    require(snapshots["base"]["revision"] == revision, "Preview points to the wrong base revision")
    candidate = snapshots["candidate"]
    require(scenario in candidate["project"]["scenarios"], "Candidate does not contain its declared scenario")
    validate_evidence(candidate, scenario, fixture, result["requestId"])

    for version in ("base", "candidate"):
        report = call(url, "POST", proposal + "/run", {"version": version})
        require(report["status"] == "passed", f"{version} preview run did not pass")
        found = any(s["scenarioId"] == scenario for s in group_scenarios(report["root"]))
        require(found == (version == "candidate"), f"{version} preview ran an unexpected scenario set")
        save(folder / f"preview-{version}.json", report)
        if fixture == "rooms":
            request = call(url, "POST", proposal + "/run", {
                "version": version, "requestId": "listRooms", "inputs": {"query.number": "101"},
            })
            require(request["status"] == "passed" and request.get("isolated"),
                    f"{version} request preview did not pass in isolation")
            check = one(request["scenario"]["steps"], f"{version} request preview step")
            require(check["requestId"] == "listRooms" and check["status"] == "passed"
                    and check["request"]["line"].endswith("/rooms/?number=101")
                    and check["response"]["status"] == 200
                    and check["response"]["body"] == [{"id": "101", "number": "101"}],
                    f"{version} request preview did not return the known room")
            save(folder / f"preview-{version}-request.json", request)
    require(pair(workspace) == original, "Preview or trial run changed the working pair")
    rules_file = workspace / "tapir.rules.json"
    rules_file.write_bytes(original[1] + b"\n")
    edited = pair(workspace)
    save(folder / "apply-conflict.json", call(url, "POST", proposal + "/apply", status=409))
    require(pair(workspace) == edited, "A stale proposal overwrote a manual rules edit")
    rules_file.write_bytes(original[1])
    applied = call(url, "POST", proposal + "/apply")
    require(applied["revision"] == snapshots["candidate"]["revision"], "Applied revision differs from the preview")
    require(pair(workspace) != original, "Apply did not update the working pair")
    committed = pair(workspace)
    call(url, "POST", proposal + "/apply")
    require(pair(workspace) == committed, "Reapplying the proposal changed the saved pair")
    call(url, "DELETE", proposal, status=204)
    call(url, "GET", proposal, status=404)
    require(pair(workspace) == committed, "Discarding the preview changed the working pair")
    return applied["revision"]


def validate_evidence(candidate, scenario, fixture, request):
    steps = candidate["project"]["scenarios"][scenario]["steps"]
    bindings = [b for b in candidate["rules"]["bindings"] if b["scenarioId"] == scenario]
    require(len(bindings) == sum(len(s.get("expect", [])) for s in steps),
            "The candidate does not preserve evidence for every assertion")
    if fixture == "products":
        assertions = {"$.body.price": "PRODUCTS-1"}
    elif request == "getRoom":
        assertions = {"$.status": None}
    else:
        assertions = {"$.status": "ROOMS-1", "$.body": "ROOMS-1"}
    for path, rule in assertions.items():
        step, index = one([(s, i) for s in steps for i, a in enumerate(s.get("expect", []))
                           if a["path"] == path and (fixture == "products" or s["requestId"] == request)],
                          f"assertion at {path}")
        binding = one([b for b in bindings if b["stepId"] == step["id"] and b["expectIndex"] == index],
                      f"evidence at {path}")
        require(binding["kind"] == ("rule" if rule else "contract") and binding.get("ruleId") == rule,
                f"Unexpected evidence for {path}")
        if fixture == "products":
            value = step["expect"][index]["value"]
            for prior in steps:
                if prior["requestId"] == "updateProductPrice":
                    break
                for name, extract in prior.get("extract", {}).items():
                    if extract == "$.body.price" and re.fullmatch(r"\{\{\s*" + re.escape(name) + r"\s*\}\}", str(value)):
                        return
            raise RuntimeError("The product check did not compare against the pre-update extracted price")


def group_scenarios(group):
    yield from group.get("main", [])
    for child in group.get("groups", []):
        yield from group_scenarios(child)


def failed_assertion(report, scenario, request, path, actual, expected):
    case = one([s for s in group_scenarios(report["root"]) if s["scenarioId"] == scenario], "saved scenario")
    step = one([s for s in case["steps"] if s["status"] == "failed"], "failed step")
    require(step["requestId"] == request, f"Unexpected failed step {step['requestId']}")
    assertion = one([a for a in step["assertions"] if not a["passed"]], "failed assertion")
    require(assertion["path"] == path and assertion["found"] and assertion.get("actual") == actual
            and assertion.get("expected") == expected,
            f"Unexpected failed assertion in {step['id']}: {assertion!r}")
    return case, step


def rooms_suite(url, revision, group, folder):
    result = chat(url, revision, SUITE, group)
    save(folder / "chat.json", result)
    require(result["requestId"] == "listRooms", "Suite chose the wrong operation")
    require(any(c["scenarioId"] == "listAvailableRooms" for c in action(result, "reuse")),
            "Suite did not reuse the manual scenario")
    require(any(c.get("question") for c in action(result, "clarify")), "Suite omitted the clarification")
    return result, one(action(result, "add"), "new suite scenario")["scenarioId"]


def missing_room(url, revision, group, folder, answer, expected_request):
    first = chat(url, revision, SINGLE, group)
    save(folder / "clarification.json", first)
    require(not first.get("proposalId") and one(first["cases"], "case")["action"] == "clarify",
            "The ambiguous rooms question did not produce a clarification")
    result = chat(url, revision, answer, group, conversationId=first["conversationId"])
    save(folder / "chat.json", result)
    require(result["requestId"] == expected_request, "Follow-up chose the wrong operation")
    case = one(result["cases"], "case")
    require(case["action"] == "add", "The follow-up did not add a scenario")
    return result, case["scenarioId"]


def run_flow(args, name, model_env):
    fixture = "products" if name == "products" else "rooms"
    folder = args.output / name
    folder.mkdir()
    workspace = folder / "project"
    shutil.copytree(EXAMPLES / fixture, workspace)
    group = "/root/" + fixture
    demo = [args.demo_api, "-addr", "127.0.0.1:0"]
    with ExitStack() as servers:
        good = servers.enter_context(serve(demo, folder / "preview-api.log"))
        env = {**model_env, URL_ENV: good}
        url = servers.enter_context(serve([args.assistant, "-project", str(workspace), "-listen", "127.0.0.1:0"],
                                          folder / "assistant.log", env))
        revision = call(url, "GET", "/v1/project")["revision"]
        if name == "suite":
            result, scenario = rooms_suite(url, revision, group, folder)
            if args.fake:
                require(len(result.get("diagnostics", [])) == 1 and result.get("generation", {}).get("attempts") == 2,
                        "The invalid model input did not trigger a retry")
                save(folder / "rejected-chat.json", result)
                original = pair(workspace)
                proposal = "/v1/proposals/" + result["proposalId"]
                call(url, "DELETE", proposal, status=204)
                call(url, "POST", proposal + "/apply", status=404)
                require(pair(workspace) == original, "Rejecting an unapplied proposal changed the working pair")
                result, scenario = rooms_suite(url, revision, group, folder)
        elif name == "missing-list":
            result, scenario = missing_room(url, revision, group, folder, "по списку", "listRooms")
        elif name == "missing-id":
            result, scenario = missing_room(url, revision, group, folder, "по ID", "getRoom")
        elif name == "selected-id":
            result = chat(url, revision, SELECTED_ID, group,
                          requestId="getRoom")
            save(folder / "chat.json", result)
            require(result["requestId"] == "getRoom", "The model changed the selected request")
            scenario = one(action(result, "add"), "missing ID scenario")["scenarioId"]
        else:
            result = chat(url, revision, PRODUCT, group)
            save(folder / "chat.json", result)
            scenario = one(action(result, "add"), "price scenario")["scenarioId"]
        applied = compare(url, result, workspace, folder, scenario, fixture)
        if name in {"suite", "missing-list"}:
            repeat = chat(url, applied, SUITE, group)
            save(folder / "repeat.json", repeat)
            require(not repeat.get("proposalId") and not action(repeat, "add")
                    and {c["scenarioId"] for c in action(repeat, "reuse")} >= {"listAvailableRooms", scenario},
                    "Repeat suite did not reuse both existing scenarios")

    saved = pair(workspace)
    with serve(demo, folder / "correct-api.log") as good:
        cli(args.tapir, workspace, good, folder / "correct.json", False)
    with serve([*demo, "-defective"], folder / "defective-api.log") as bad:
        failure = cli(args.tapir, workspace, bad, folder / "defective.json", True)
    require(pair(workspace) == saved, "CLI runs modified the saved project")
    if name in {"suite", "missing-list"}:
        failed_assertion(failure, scenario, "listRooms", "$.body", [{"id": "101", "number": "101"}], [])
    elif name in {"missing-id", "selected-id"}:
        failed_assertion(failure, scenario, "getRoom", "$.status", 200, 404)
    else:
        case, read = failed_assertion(failure, scenario, "getProduct", "$.body.price", -1, 1999)
        reject = one([step for step in case["steps"] if step["requestId"] == "updateProductPrice"], "update step")
        require(reject["status"] == "passed" and any(
            a["path"] == "$.status" and a["passed"] and a["actual"] == a["expected"] == 422
            for a in reject["assertions"]), "The update step did not assert the 422 rejection")
        product_id = one([step["response"]["body"]["id"] for step in case["steps"]
                          if step["requestId"] == "createProduct"], "created product ID")
        require(read["request"]["line"].endswith("/products/" + product_id)
                and reject["request"]["line"].endswith("/products/" + product_id + "/price"),
                "Update and read did not use the generated product ID")
    print(f"{name}: correct API passed, defective API failed on the expected assertion")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--assistant", required=True, help="path to the tapir-assistant binary")
    parser.add_argument("--tapir", required=True, help="path to the core tapir binary")
    parser.add_argument("--demo-api", required=True, help="path to the demo fixture binary")
    parser.add_argument("--output", required=True, type=Path, help="new directory for projects and JSON reports")
    parser.add_argument("--fake", action="store_true", help="use the deterministic model adapter fixture")
    flows = ("suite", "missing-list", "missing-id", "products")
    parser.add_argument("--flow", action="append", choices=(*flows, "selected-id"), help="run a selected flow; can be repeated")
    args = parser.parse_args()
    args.output = args.output.resolve()
    model_env = dict(os.environ)
    provider = "openai-compatible" if args.fake else model_env.get("TAPIR_LLM_PROVIDER") or "openai-compatible"
    if provider == "gigachat":
        require(model_env.get("TAPIR_LLM_GIGACHAT_KEY_FILE"), "Set TAPIR_LLM_GIGACHAT_KEY_FILE")
        model_env["TAPIR_LLM_MODEL"] = model_env.get("TAPIR_LLM_MODEL") or "GigaChat-2"
    elif not args.fake:
        require(provider == "openai-compatible", f"Unsupported model provider: {provider}")
        require(all(model_env.get(var) for var in ("TAPIR_LLM_BASE_URL", "TAPIR_LLM_MODEL")),
                "Set TAPIR_LLM_BASE_URL and TAPIR_LLM_MODEL, or use --fake")
    model_env["TAPIR_LLM_PROVIDER"] = provider
    args.output.mkdir()
    with ExitStack() as servers:
        if args.fake:
            import sys
            model_env["TAPIR_LLM_BASE_URL"] = servers.enter_context(serve(
                [sys.executable, "-B", str(EXAMPLES / "acceptance" / "fake_provider.py")], args.output / "model.log"))
            model_env["TAPIR_LLM_MODEL"] = "acceptance-fixture"
            model_env.pop("TAPIR_LLM_API_KEY", None)
        metadata = {}
        for name in dict.fromkeys(args.flow or flows):
            run_flow(args, name, model_env)
            for filename in ("chat.json", "clarification.json", "rejected-chat.json", "repeat.json"):
                chat_file = args.output / name / filename
                if not chat_file.exists():
                    continue
                actual = json.loads(chat_file.read_bytes()).get("generation", {})
                require(actual.get("model") == model_env["TAPIR_LLM_MODEL"]
                        and actual.get("provider") == provider
                        and isinstance(actual.get("instructionVersion"), str)
                        and actual["instructionVersion"]
                        and isinstance(actual.get("temperature"), (int, float))
                        and isinstance(actual.get("maxTokens"), int) and actual["maxTokens"] > 0
                        and isinstance(actual.get("attempts"), int) and actual["attempts"] > 0,
                        f"Missing or invalid model metadata in {chat_file}")
                metadata[f"{name}/{filename}"] = actual
            save(args.output / "model.json", metadata)
    print(f"Acceptance reports: {args.output}")


if __name__ == "__main__":
    main()
