"""
Minimal MCP stdio server for the formula explainer.
"""

import json
import sys
import traceback

from formula_friend import DEFAULT_MODEL, explain_formula


SERVER_INFO = {
    "name": "formula-friend",
    "version": "0.1.0",
}

PROTOCOL_VERSION = "2025-11-05"

TOOL = {
    "name": "explain_formula",
    "description": (
        "Explain math notation for beginners. If an image is provided, also "
        "return approximate callouts and create an annotated copy with boxes."
    ),
    "inputSchema": {
        "type": "object",
        "additionalProperties": False,
        "properties": {
            "text": {
                "type": "string",
                "description": "Optional typed formula or question.",
            },
            "image_path": {
                "type": "string",
                "description": "Optional local image path containing the formula.",
            },
            "annotate_output": {
                "type": "string",
                "description": "Optional output path for the annotated image.",
            },
            "model": {
                "type": "string",
                "description": f"OpenAI model to use. Default: {DEFAULT_MODEL}.",
            },
            "max_output_tokens": {
                "type": "integer",
                "description": "Maximum output tokens. Default: 1800.",
            },
        },
    },
}


def send(message):
    sys.stdout.write(json.dumps(message) + "\n")
    sys.stdout.flush()


def make_text_summary(result):
    lines = [
        f"Big Picture: {result['overview']}",
        f"How To Read It Out Loud: {result['plain_reading']}",
        "Symbols:",
    ]
    for row in result["symbols"]:
        lines.append(f"- {row['symbol']}: {row['spoken']} -> {row['meaning']}")
    if result["image_callouts"]:
        lines.append("Image Callouts:")
        for row in result["image_callouts"]:
            box = row["box"]
            lines.append(
                f"- {row['label']} at {row['location_hint']} "
                f"[{box['left']},{box['top']},{box['right']},{box['bottom']}]"
            )
    if result.get("annotated_image"):
        lines.append(f"Annotated Image: {result['annotated_image']}")
    return "\n".join(lines)


def handle_initialize(message):
    send({
        "jsonrpc": "2.0",
        "id": message["id"],
        "result": {
            "protocolVersion": PROTOCOL_VERSION,
            "capabilities": {
                "tools": {},
            },
            "serverInfo": SERVER_INFO,
        },
    })


def handle_tools_list(message):
    send({
        "jsonrpc": "2.0",
        "id": message["id"],
        "result": {
            "tools": [TOOL],
        },
    })


def handle_tools_call(message):
    params = message.get("params", {})
    name = params.get("name")
    arguments = params.get("arguments", {})

    if name != "explain_formula":
        send({
            "jsonrpc": "2.0",
            "id": message["id"],
            "error": {
                "code": -32601,
                "message": f"Unknown tool: {name}",
            },
        })
        return

    try:
        result = explain_formula(
            text=arguments.get("text"),
            image_path=arguments.get("image_path"),
            annotate_output=arguments.get("annotate_output"),
            model=arguments.get("model", DEFAULT_MODEL),
            max_output_tokens=arguments.get("max_output_tokens", 1800),
        )
        send({
            "jsonrpc": "2.0",
            "id": message["id"],
            "result": {
                "content": [
                    {
                        "type": "text",
                        "text": make_text_summary(result),
                    }
                ],
                "structuredContent": result,
            },
        })
    except Exception as exc:
        send({
            "jsonrpc": "2.0",
            "id": message["id"],
            "result": {
                "isError": True,
                "content": [
                    {
                        "type": "text",
                        "text": f"{type(exc).__name__}: {exc}",
                    }
                ],
            },
        })


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue

        try:
            message = json.loads(line)
        except json.JSONDecodeError:
            continue

        method = message.get("method")
        if method == "initialize":
            handle_initialize(message)
        elif method == "notifications/initialized":
            continue
        elif method == "tools/list":
            handle_tools_list(message)
        elif method == "tools/call":
            handle_tools_call(message)
        elif "id" in message:
            send({
                "jsonrpc": "2.0",
                "id": message["id"],
                "error": {
                    "code": -32601,
                    "message": f"Unknown method: {method}",
                },
            })


if __name__ == "__main__":
    try:
        main()
    except Exception:
        traceback.print_exc(file=sys.stderr)
        raise
