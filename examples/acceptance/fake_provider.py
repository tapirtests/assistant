"""Small OpenAI-compatible fixture for the acceptance dialog."""

from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json

from run import PRODUCT, SELECTED_ID, SINGLE, SUITE


def source(step, index, evidence, rule=None):
    binding = {"stepId": step, "expectIndex": index, "kind": "rule" if rule else "contract",
               "description": evidence}
    if rule:
        binding["ruleId"] = rule
    return binding


def step(step_id, request, inputs, checks, extract=None):
    result = {"id": step_id, "type": "request", "requestId": request, "inputs": inputs,
              "expect": [{"path": path, "op": "equals", "value": value} for path, value in checks]}
    if extract:
        result["extract"] = extract
    return result


def add(title, scenario, steps, evidence):
    return {"case": title, "action": "add", "scenarioId": scenario,
            "scenario": {"name": title, "steps": steps}, "expectations": evidence}


def missing_list(input_name="query.number"):
    return add("Поиск отсутствующего номера", "findMissingRoom", [
        step("checkEmptyList", "listRooms", {input_name: "999999"}, [("$.status", 200), ("$.body", [])]),
    ], [
        source("checkEmptyList", 0, "Фильтр без совпадений возвращает 200.", "ROOMS-1"),
        source("checkEmptyList", 1, "Фильтр без совпадений возвращает пустой массив.", "ROOMS-1"),
    ])


def reuse(title, scenario_id, existing):
    steps = [{"stepId": s["id"], "requestId": s["requestId"], "inputs": s.get("inputs", {}),
              "expect": s["expect"]} for s in existing[scenario_id]["steps"]]
    return {"case": title, "action": "reuse", "scenarioId": scenario_id,
            "reuseProof": {"callAlias": scenario_id, "steps": steps}}


def reply(context):
    message = context["message"]
    if message == SUITE:
        existing = context["project"]["scenarios"]
        missing = next((name for name, scenario in existing.items()
                        if any(s.get("inputs", {}).get("query.number") == "999999" for s in scenario["steps"])), None)
        added_or_reused = (
            reuse("Поиск отсутствующего номера", missing, existing)
            if missing else missing_list("query.unknown" if not context.get("feedback") else "query.number")
        )
        return {"mode": "suite", "requestId": "listRooms", "cases": [
            reuse("Известный номер", "listAvailableRooms", existing),
            added_or_reused,
            {"case": "Пустой фильтр", "action": "clarify", "question": "Что должен вернуть GET /rooms/ с пустым фильтром?"},
        ]}
    if message == SINGLE:
        return {"mode": "single", "cases": [{"case": "Номер отсутствует", "action": "clarify",
                                            "question": "Получение по ID или поиск по списку?"}]}
    if message in {"по списку", "по ID", SELECTED_ID}:
        if message != SELECTED_ID and not any(SINGLE in line for line in context.get("history", [])):
            raise ValueError("the follow-up has no prior user turn")
        if message == "по списку":
            return {"mode": "single", "requestId": "listRooms", "cases": [missing_list()]}
        return {"mode": "single", "requestId": "getRoom", "cases": [
            add("Получение отсутствующего номера", "getMissingRoom",
                [step("checkMissingId", "getRoom", {"path.id": "999999"}, [("$.status", 404)])],
                [source("checkMissingId", 0, "Контракт чтения отсутствующего ID предусматривает 404.")])
        ]}
    if message == PRODUCT:
        return {"mode": "single", "requestId": "updateProductPrice", "cases": [
            add("Цена сохранилась после отказа", "rejectedPriceStaysSame", [
                step("create", "createProduct", {"body.name": "Desk lamp", "body.price": 1999},
                     [("$.status", 201)], {"productId": "$.body.id", "originalPrice": "$.body.price"}),
                step("reject", "updateProductPrice", {"path.id": "{{productId}}", "body.price": -1},
                     [("$.status", 422)]),
                step("verifyPrice", "getProduct", {"path.id": "{{productId}}"},
                     [("$.status", 200), ("$.body.price", "{{originalPrice}}")]),
            ], [
                source("create", 0, "Контракт создания товара предусматривает 201."),
                source("reject", 0, "Контракт отклонения отрицательной цены предусматривает 422."),
                source("verifyPrice", 0, "Контракт чтения существующего товара предусматривает 200."),
                source("verifyPrice", 1, "Отклонённое обновление сохраняет прежнюю цену.", "PRODUCTS-1"),
            ]),
        ]}
    raise ValueError(f"unrecognized acceptance prompt {message!r}")


class ModelHandler(BaseHTTPRequestHandler):
    def do_POST(self):
        if self.path != "/chat/completions":
            self.send_error(404)
            return
        try:
            request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            proposal = reply(json.loads(request["messages"][1]["content"]))
        except (ValueError, KeyError) as error:
            self.send_error(400, str(error))
            return
        output = {"choices": [{"message": {"content": json.dumps(proposal)}, "finish_reason": "stop"}]}
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(output).encode())


if __name__ == "__main__":
    with ThreadingHTTPServer(("127.0.0.1", 0), ModelHandler) as server:
        print(f"http://127.0.0.1:{server.server_port}", flush=True)
        server.serve_forever()
