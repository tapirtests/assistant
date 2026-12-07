package provider

import "encoding/json"

// Keep proposal fields in generation order: target, then scenarios, then
// assertion sources. This helps the model link evidence to emitted steps.
var gigaChatResponseFormat = json.RawMessage(`{
  "type": "json_schema",
  "schema": {
    "type": "object",
    "properties": {
      "mode": {"type": "string"},
      "requestId": {"type": "string"},
      "cases": {
        "type": "array",
        "items": {
          "type": "object",
          "properties": {
            "case": {"type": "string"},
            "action": {"type": "string", "enum": ["add", "reuse", "clarify", "show"]},
            "scenarioId": {"type": "string"},
            "scenario": {
              "type": "object",
              "properties": {
                "name": {"type": "string"},
                "steps": {
                  "type": "array",
                  "items": {
                    "type": "object",
                    "properties": {
                      "id": {"type": "string"},
                      "type": {"type": "string", "enum": ["request"]},
                      "requestId": {"type": "string"},
                      "inputs": {"type": "object", "additionalProperties": true},
                      "expect": {
                        "type": "array",
                        "items": {
                          "type": "object",
                          "properties": {"path": {"type": "string"}, "op": {"type": "string"}, "value": {}},
                          "required": ["path", "op"],
                          "additionalProperties": false
                        }
                      },
                      "extract": {"type": "object", "additionalProperties": {"type": "string"}},
                      "timeout": {"type": "integer"},
                      "description": {"type": "string"},
                      "ignoreError": {"type": "boolean"}
                    },
                    "required": ["id", "type", "requestId", "expect"],
                    "additionalProperties": false
                  }
                },
                "description": {"type": "string"},
                "inputs": {
                  "type": "array",
                  "items": {
                    "type": "object",
                    "properties": {"name": {"type": "string"}, "default": {}, "description": {"type": "string"}},
                    "required": ["name"],
                    "additionalProperties": false
                  }
                },
                "outputs": {
                  "type": "array",
                  "items": {
                    "type": "object",
                    "properties": {"name": {"type": "string"}, "value": {}},
                    "required": ["name", "value"],
                    "additionalProperties": false
                  }
                }
              },
              "required": ["steps"],
              "additionalProperties": false
            },
            "expectations": {
              "type": "array",
              "items": {
                "type": "object",
                "properties": {
                  "stepId": {"type": "string"},
                  "expectIndex": {"type": "integer"},
                  "kind": {"type": "string", "enum": ["contract", "rule", "hypothesis"]},
                  "ruleId": {"type": "string"},
                  "description": {"type": "string"}
                },
                "required": ["stepId", "expectIndex", "kind", "description"],
                "additionalProperties": false
              },
              "description": "Required sources for each assertion on add. Empty for other actions."
            },
            "reuseProof": {
              "type": "object",
              "properties": {
                "callAlias": {"type": "string"},
                "callInputs": {"type": "object", "additionalProperties": true},
                "steps": {
                  "type": "array",
                  "items": {
                    "type": "object",
                    "properties": {
                      "stepId": {"type": "string"},
                      "requestId": {"type": "string"},
                      "inputs": {"type": "object", "additionalProperties": true},
                      "expect": {
                        "type": "array",
                        "items": {
                          "type": "object",
                          "properties": {"path": {"type": "string"}, "op": {"type": "string"}, "value": {}},
                          "required": ["path", "op"],
                          "additionalProperties": false
                        }
                      }
                    },
                    "required": ["stepId", "requestId", "expect"],
                    "additionalProperties": false
                  }
                }
              },
              "required": ["callAlias", "steps"],
              "additionalProperties": false
            },
            "question": {"type": "string"},
            "ruleId": {"type": "string"},
            "call": {
              "type": "object",
              "properties": {
                "scenarioId": {"type": "string"},
                "alias": {"type": "string"},
                "inputs": {"type": "object", "additionalProperties": true},
                "outputs": {"type": "object", "additionalProperties": {"type": "string"}}
              },
              "required": ["scenarioId"],
              "additionalProperties": false
            }
          },
          "required": ["case", "action", "expectations"],
          "additionalProperties": false
        }
      },
      "ruleChange": {
        "type": "object",
        "properties": {
          "action": {"type": "string", "enum": ["add", "update"]},
          "rule": {
            "type": "object",
            "properties": {
              "id": {"type": "string"},
              "description": {"type": "string"},
              "requestIds": {"type": "array", "items": {"type": "string"}},
              "source": {"type": "string"}
            },
            "required": ["id", "description", "requestIds", "source"],
            "additionalProperties": false
          }
        },
        "required": ["action", "rule"],
        "additionalProperties": false
      }
    },
    "required": ["mode", "cases"],
    "additionalProperties": false
  }
}`)

const gigaChatOutputInstructions = `

When returning a test, place requestId at the top level and in each applicable step. Use the user's exact selected requestId as the top-level requestId if one was provided. For each new scenario, supply scenarioId and scenario.steps. Each checked step must have an expect array with the actual assertion; an explanation in expectations only cites the source and does not create an assertion.
For reuse, only use an ID found in project.scenarios and in the selected group's calls. Include reuseProof.callAlias and reuseProof.steps with the actual existing inputs and assertions. If no such scenario exists, use add or clarify. A previous draft is never saved and cannot be reused. On validation feedback, repair the draft while keeping correct IDs, step assertions and sources.`
