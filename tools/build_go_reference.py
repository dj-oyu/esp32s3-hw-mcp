"""Generate derived Go runtime metadata from the existing S3 reference pipeline."""

import argparse
import asyncio
import json
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
from server import esp32s3_mcp as reference
from tools import asm_toolchain as asm


def recipe(row):
    name = row["name"]
    got = asm.syntax_operands(row.get("assembler_syntax") or "")
    out = {"instruction": name, "manual_instruction_word": row.get("instruction_word"),
           "citation": {"page": row.get("instruction_word_page"), "what": f"1.8 {name} instruction word"}}
    if not got["mnemonic"]:
        return {**out, "status": "no_syntax"}
    if got["mnemonic"].upper() != name.upper():
        return {**out, "status": "syntax_names_other_instruction", "syntax_mnemonic": got["mnemonic"],
                "syntax_page": row.get("assembler_syntax_page")}
    fields, unsupported = asm.parse_layout((row.get("instruction_word") or "").split("\n"))
    if unsupported:
        return {**out, "status": "layout_not_machine_readable", "unsupported_tokens": unsupported,
                "note": "the extracted instruction-word diagram is not a pure field list, so no encoding "
                        "can be derived from it; fix the extraction for this instruction"}
    if not fields:
        return {**out, "status": "layout_empty"}
    widths = asm.operand_widths(fields)
    matched, unmatched = asm.match_operands(got, fields)
    if unmatched:
        return {**out, "status": "layout_operand_not_in_syntax", "diagram_operands": sorted(widths),
                "unmatched": unmatched}
    out["samples"] = []
    for variant in (0, 1):
        values, rendered = asm.synthesise(matched, widths, variant)
        derived = asm.encode_from_manual(fields, values)
        out["samples"].append({"assembly": f"{name} {', '.join(rendered)}", "operands": values,
                               "manual_word": derived["word"], "manual_bits": derived["bits"],
                               "field_detail": derived["fields_used"]})
    return out


async def generate():
    server = reference.build_server()

    async def call(name, args=None):
        result = await server.call_tool(name, args or {})
        if isinstance(result, tuple):
            return result[1]
        if isinstance(result, dict):
            return result
        if result.structured_content is not None:
            return result.structured_content
        if result.content and hasattr(result.content[0], "text"):
            return json.loads(result.content[0].text)
        raise TypeError(type(result))

    async def resource(uri):
        contents = await server.read_resource(uri)
        return next(iter(contents)).content

    tools = [t.model_dump(by_alias=True, exclude_none=True) for t in await server.list_tools()]
    resources = [r.model_dump(by_alias=True, exclude_none=True) for r in await server.list_resources()]
    reg = reference.registry.describe(with_counts=True)
    for artifact, spec in zip(reg["artifacts"], reference.registry.ARTIFACTS, strict=True):
        artifact["file"] = None
        artifact["root"] = spec["root"]
        artifact["relpath"] = spec["file"].replace(chr(92), "/") if spec.get("file") else None
        artifact["artifact_is_root"] = bool(spec.get("artifact_is_root"))
        artifact["unit"] = spec.get("unit")
        artifact.pop("bytes", None)
        if artifact["route_kind"] in ("source_document", "local_optional", "external_tool"):
            for key in ("records", "records_error"):
                artifact.pop(key, None)
            artifact["present"] = False
    reg["summary"]["present"] = sum(item["present"] for item in reg["artifacts"])
    data = {
        "tools": tools, "resources": resources, "docs": reference.DOCS, "corpus_hint": reference.CORPUS_HINT,
        "stages": reference.PIPELINE_RULE["stage_numbers"], "pipeline_rule": reference.PIPELINE_RULE,
        "registry": {k: v for k, v in reg.items() if k != "roots"},
        "sources": await resource("esp32s3://docs/sources"),
        "peripherals": (await call("list_peripherals"))["peripherals"],
        "timing": await call("measured_timing"), "semantics": await call("example_measured_semantics"),
        "errata": await call("manual_errata"),
        "costs": await call("measured_costs"),
        "cost_estimate": await call("pie_cost_estimate", {"blocks": 1, "instructions_per_block": 1, "runs": 1}),
        "analysis": await call("analyze_sequence", {"instructions": ["EE.ANDQ"]}),
        "pipeline_example": await call("instruction_pipeline", {"name": "EE.SRCMB.S16.QACC"}),
        "pipeline_missing": await call("instruction_pipeline", {"name": "LD.QR"}),
        "encodings": {row["name"]: recipe(row) for row in reference.instructions()},
    }
    return (json.dumps(data, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n").encode()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--check", action="store_true")
    args = parser.parse_args()
    target = ROOT / "go_reference.json"
    payload = asyncio.run(generate())
    if args.check:
        if target.read_bytes() != payload:
            raise SystemExit("Regenerate go_reference.json with tools/build_go_reference.py")
    else:
        target.write_bytes(payload)


if __name__ == "__main__":
    main()
