"""
Beginner-friendly math notation explainer powered by the OpenAI Responses API.

Examples:
    python formula_friend.py --text "q̃(g|u) = (1 - α) q(g|u) + α p(g|u)"
    python formula_friend.py --image /tmp/slide.png
    echo "KL(p || q̃)" | python formula_friend.py --stdin

Environment:
    export OPENAI_API_KEY="your_api_key_here"
"""

import argparse
import base64
import json
import mimetypes
import os
from pathlib import Path
import sys
import textwrap
import urllib.error
import urllib.request


API_URL = "https://api.openai.com/v1/responses"
DEFAULT_MODEL = "gpt-5.2"


SCHEMA = {
    "type": "object",
    "additionalProperties": False,
    "properties": {
        "overview": {"type": "string"},
        "plain_reading": {"type": "string"},
        "symbols": {
            "type": "array",
            "items": {
                "type": "object",
                "additionalProperties": False,
                "properties": {
                    "symbol": {"type": "string"},
                    "spoken": {"type": "string"},
                    "meaning": {"type": "string"},
                },
                "required": ["symbol", "spoken", "meaning"],
            },
        },
        "line_by_line": {
            "type": "array",
            "items": {"type": "string"},
        },
        "image_callouts": {
            "type": "array",
            "items": {
                "type": "object",
                "additionalProperties": False,
                "properties": {
                    "label": {"type": "string"},
                    "location_hint": {"type": "string"},
                    "meaning": {"type": "string"},
                    "box": {
                        "type": "object",
                        "additionalProperties": False,
                        "properties": {
                            "left": {"type": "integer"},
                            "top": {"type": "integer"},
                            "right": {"type": "integer"},
                            "bottom": {"type": "integer"},
                        },
                        "required": ["left", "top", "right", "bottom"],
                    },
                },
                "required": ["label", "location_hint", "meaning", "box"],
            },
        },
        "easy_version": {"type": "string"},
        "follow_up_prompt": {"type": "string"},
    },
    "required": [
        "overview",
        "plain_reading",
        "symbols",
        "line_by_line",
        "image_callouts",
        "easy_version",
        "follow_up_prompt",
    ],
}


def build_parser():
    parser = argparse.ArgumentParser(
        description="Explain math notation in beginner-friendly language.",
    )
    parser.add_argument(
        "--text",
        help="Formula or text to explain.",
    )
    parser.add_argument(
        "--image",
        help="Optional local image path containing the formula or slide.",
    )
    parser.add_argument(
        "--stdin",
        action="store_true",
        help="Read formula text from standard input.",
    )
    parser.add_argument(
        "--model",
        default=DEFAULT_MODEL,
        help=f"OpenAI model to use (default: {DEFAULT_MODEL}).",
    )
    parser.add_argument(
        "--annotate-output",
        help="Path for an annotated output image. If omitted, a sibling file is created automatically.",
    )
    parser.add_argument(
        "--max-output-tokens",
        type=int,
        default=1800,
        help="Max tokens for the model response (default: 1800).",
    )
    return parser


def read_stdin_if_requested(args):
    if not args.stdin:
        return None
    data = sys.stdin.read().strip()
    return data or None


def read_image_as_data_url(path):
    mime_type, _ = mimetypes.guess_type(path)
    mime_type = mime_type or "application/octet-stream"
    with open(path, "rb") as f:
        raw = f.read()
    encoded = base64.b64encode(raw).decode("ascii")
    return f"data:{mime_type};base64,{encoded}"


def build_input(text, image_path):
    content = []
    if text:
        content.append({
            "type": "input_text",
            "text": text,
        })
    if image_path:
        content.append({
            "type": "input_image",
            "image_url": read_image_as_data_url(image_path),
            "detail": "high",
        })
    return [{"role": "user", "content": content}]


def build_payload(text, image_path, model, max_output_tokens):
    instructions = textwrap.dedent(
        """
        You explain math and notation for complete beginners.
        Rules:
        - Use simple everyday language.
        - Never refer to a symbol only by name when the symbol can also be shown.
          Example: write "α (alpha)" instead of only "alpha".
        - If a symbol has decoration, show it exactly. Example: "q̃" should be described
          as "q with a tilde on top".
        - Explain every Greek letter, unusual symbol, and index variable that appears.
        - Assume the user may not know what a probability distribution, divergence, or
          conditional probability is. Briefly define those in plain language if needed.
        - Keep the explanation accurate but non-technical.
        - If the input is an image, first read the visible formula and notation from it.
        - If the input is an image, include image_callouts with approximate boxes for the
          important visible parts.
        - Each box must use integer coordinates on a 0..1000 scale, where (0,0) is the
          top-left corner and (1000,1000) is the bottom-right corner.
        - Only include callouts for things that are actually visible in the image.
        """
    ).strip()

    user_prompt = "Explain the formula/notation in the input."

    if text and image_path:
        user_prompt += " Use both the typed text and the image."
    elif image_path and not text:
        user_prompt += " The only source is the image."

    return {
        "model": model,
        "instructions": instructions,
        "input": build_input(f"{user_prompt}\n\n{text}" if text else user_prompt, image_path),
        "max_output_tokens": max_output_tokens,
        "text": {
            "format": {
                "type": "json_schema",
                "name": "formula_explanation",
                "strict": True,
                "schema": SCHEMA,
            }
        },
    }


def extract_text(response_json):
    for item in response_json.get("output", []):
        if item.get("type") != "message":
            continue
        for content in item.get("content", []):
            if content.get("type") == "output_text":
                return content.get("text", "")
            if content.get("type") == "refusal":
                raise RuntimeError(f"Model refusal: {content.get('refusal', 'Request refused.')}")
    raise RuntimeError("No text content found in API response.")


def call_openai(payload, api_key):
    req = urllib.request.Request(
        API_URL,
        data=json.dumps(payload).encode("utf-8"),
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
        },
        method="POST",
    )

    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            body = resp.read().decode("utf-8")
    except urllib.error.HTTPError as exc:
        details = exc.read().decode("utf-8", errors="replace")
        raise RuntimeError(f"API request failed ({exc.code}): {details}") from exc
    except urllib.error.URLError as exc:
        raise RuntimeError(f"Network error while calling OpenAI: {exc}") from exc

    return json.loads(body)


def print_section(title, body):
    print(title)
    print(body.strip())
    print()


def print_symbol_table(symbols):
    print("Symbols")
    if not symbols:
        print("No unusual symbols found.\n")
        return

    for row in symbols:
        symbol = row["symbol"].strip() or "?"
        spoken = row["spoken"].strip()
        meaning = row["meaning"].strip()
        print(f"- {symbol} | say: {spoken} | means: {meaning}")
    print()


def print_lines(lines):
    print("Line By Line")
    if not lines:
        print("No line-by-line explanation available.\n")
        return
    for idx, line in enumerate(lines, start=1):
        print(f"{idx}. {line}")
    print()


def print_callouts(callouts):
    print("Image Callouts")
    if not callouts:
        print("No image callouts available.\n")
        return

    for row in callouts:
        box = row["box"]
        print(
            f"- {row['label']} | {row['location_hint']} | means: {row['meaning']} "
            f"| box: ({box['left']}, {box['top']}) to ({box['right']}, {box['bottom']})"
        )
    print()


def default_annotated_path(image_path):
    path = Path(image_path)
    return str(path.with_name(f"{path.stem}.annotated{path.suffix or '.png'}"))


def clamp(value, lower, upper):
    return max(lower, min(upper, value))


def annotate_image(image_path, output_path, callouts):
    from PIL import Image, ImageDraw, ImageFont

    image = Image.open(image_path).convert("RGB")
    width, height = image.size
    draw = ImageDraw.Draw(image)
    font = ImageFont.load_default()
    colors = [
        "#ff3b30",
        "#007aff",
        "#34c759",
        "#ff9500",
        "#af52de",
        "#00c7be",
    ]

    for idx, row in enumerate(callouts, start=1):
        color = colors[(idx - 1) % len(colors)]
        box = row["box"]
        left = clamp(round(box["left"] * width / 1000), 0, width - 1)
        top = clamp(round(box["top"] * height / 1000), 0, height - 1)
        right = clamp(round(box["right"] * width / 1000), left + 1, width)
        bottom = clamp(round(box["bottom"] * height / 1000), top + 1, height)

        draw.rectangle((left, top, right, bottom), outline=color, width=4)
        label = f"{idx}. {row['label']}"
        text_box = draw.textbbox((0, 0), label, font=font)
        text_w = text_box[2] - text_box[0]
        text_h = text_box[3] - text_box[1]
        tag_left = left
        tag_top = max(0, top - text_h - 8)
        tag_right = min(width, tag_left + text_w + 10)
        tag_bottom = min(height, tag_top + text_h + 6)
        draw.rectangle((tag_left, tag_top, tag_right, tag_bottom), fill=color)
        draw.text((tag_left + 5, tag_top + 3), label, fill="white", font=font)

    image.save(output_path)


def explain_formula(text=None, image_path=None, model=DEFAULT_MODEL, max_output_tokens=1800,
                    annotate_output=None, api_key=None):
    if not text and not image_path:
        raise ValueError("text or image_path is required")

    api_key = api_key or os.environ.get("OPENAI_API_KEY")
    if not api_key:
        raise RuntimeError("Missing OPENAI_API_KEY.")

    payload = build_payload(
        text=text,
        image_path=image_path,
        model=model,
        max_output_tokens=max_output_tokens,
    )
    response_json = call_openai(payload, api_key)
    parsed = json.loads(extract_text(response_json))

    annotated_path = None
    if image_path and parsed["image_callouts"]:
        annotated_path = annotate_output or default_annotated_path(image_path)
        annotate_image(image_path, annotated_path, parsed["image_callouts"])
        parsed["annotated_image"] = annotated_path
    else:
        parsed["annotated_image"] = None

    return parsed


def main():
    parser = build_parser()
    args = parser.parse_args()

    stdin_text = read_stdin_if_requested(args)
    text = args.text or stdin_text

    if not text and not args.image:
        parser.error("provide at least one of --text, --stdin, or --image")

    if args.image and not os.path.exists(args.image):
        parser.error(f"image not found: {args.image}")
    if args.annotate_output and not args.image:
        parser.error("--annotate-output requires --image")

    try:
        parsed = explain_formula(
            text=text,
            image_path=args.image,
            model=args.model,
            max_output_tokens=args.max_output_tokens,
            annotate_output=args.annotate_output,
        )
    except (RuntimeError, ValueError) as exc:
        print(str(exc), file=sys.stderr)
        if str(exc) == "Missing OPENAI_API_KEY.":
            print('Example: export OPENAI_API_KEY="your_api_key_here"', file=sys.stderr)
        sys.exit(1)

    print_section("Big Picture", parsed["overview"])
    print_section("How To Read It Out Loud", parsed["plain_reading"])
    print_symbol_table(parsed["symbols"])
    print_lines(parsed["line_by_line"])
    print_callouts(parsed["image_callouts"])
    print_section("Super Simple Version", parsed["easy_version"])
    print_section("Good Next Question", parsed["follow_up_prompt"])

    if parsed["annotated_image"]:
        print_section("Annotated Image", parsed["annotated_image"])


if __name__ == "__main__":
    main()
