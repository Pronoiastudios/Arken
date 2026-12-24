"""Expected request text from the examples in the user guide."""

from pathlib import Path


def documented_prompts():
    guide = (Path(__file__).resolve().parents[1] / "docs" / "INSTRUCTIONS.md").read_text()
    section = guide.split("## The default system message\n", 1)[1].split("\n## ", 1)[0]
    interactive, replacement = [block.split("\n```", 1)[0] for block in section.split("```text\n")[1:]]
    mode, = (p for p in interactive.split("\n\n") if p.startswith("Arken announces"))
    return interactive, interactive.replace(mode, replacement)
