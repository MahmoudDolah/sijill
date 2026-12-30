"""Draw docs/img/memory-vs-no-memory.svg for the README.

The numbers are copied from eval/results/README.md (judge prompt v2). Accuracy is
the LongMemEval-S re-run after the self-retrieval fix: A0 = no memory, A3 = the
default config (memory tools + projector + L0). Latency is from the earlier run
(A0 against A1, memory tools), the only one with latency records. Update the
numbers here and re-run when the results change:

    python3 docs/img/make_readme_chart.py
"""

from pathlib import Path

ACCURACY = [  # (label line 1, label line 2, A0 %, A3 %), LongMemEval-S, after the fix
    ("LongMemEval", "Qwen3-4B", 16.7, 28.8),
    ("LongMemEval", "Qwen3-8B", 16.7, 35.6),
]
LATENCY = [  # median seconds per answer, Qwen3-8B, A0 against A1, earlier run
    ("LongMemEval", "Qwen3-8B", 23.0, 9.3),
    ("Dogfood", "Qwen3-8B", 40.9, 8.0),
]

W, H = 820, 380
TOP, BOTTOM = 92, 300  # plot area y range
BAR, GAP = 26, 2


def panel(x0, width, title, subtitle, rows, ymax, ticks, fmt):
    out = [
        f'<text x="{x0}" y="{TOP - 34}" class="t">{title}</text>',
        f'<text x="{x0}" y="{TOP - 16}" class="s">{subtitle}</text>',
    ]
    plot_x = x0 + 34
    plot_w = width - 34

    def y(v):
        return BOTTOM - (BOTTOM - TOP) * v / ymax

    for t in ticks:
        out.append(f'<line x1="{plot_x}" x2="{x0 + width}" y1="{y(t):.1f}" y2="{y(t):.1f}" class="g"/>')
        out.append(f'<text x="{plot_x - 6}" y="{y(t) + 4:.1f}" class="a" text-anchor="end">{fmt(t)}</text>')
    step = plot_w / len(rows)
    for i, (l1, l2, a0, a1) in enumerate(rows):
        cx = plot_x + step * (i + 0.5)
        for j, (v, cls) in enumerate(((a0, "b0"), (a1, "b1"))):
            bx = cx - BAR - GAP / 2 + j * (BAR + GAP)
            top = y(v)
            h = BOTTOM - top
            r = 4
            # Rounded data end, square at the baseline.
            out.append(
                f'<path class="{cls}" d="M{bx:.1f},{BOTTOM} V{top + r:.1f} '
                f"Q{bx:.1f},{top:.1f} {bx + r:.1f},{top:.1f} H{bx + BAR - r:.1f} "
                f'Q{bx + BAR:.1f},{top:.1f} {bx + BAR:.1f},{top + r:.1f} V{BOTTOM} Z">'
                f"<title>{l1}, {l2}, {'no memory' if j == 0 else 'Sijill'}: {fmt(v)}</title></path>"
            )
            out.append(
                f'<text x="{bx + BAR / 2:.1f}" y="{top - 6:.1f}" class="v" text-anchor="middle">{fmt(v)}</text>'
            )
        out.append(f'<text x="{cx:.1f}" y="{BOTTOM + 20}" class="a" text-anchor="middle">{l1}</text>')
        out.append(f'<text x="{cx:.1f}" y="{BOTTOM + 36}" class="a" text-anchor="middle">{l2}</text>')
    out.append(f'<line x1="{plot_x}" x2="{x0 + width}" y1="{BOTTOM}" y2="{BOTTOM}" class="ax"/>')
    return out


def main():
    parts = [
        f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 {W} {H}" width="{W}" height="{H}" '
        'font-family="-apple-system, BlinkMacSystemFont, Segoe UI, Helvetica, Arial, sans-serif" '
        'role="img" aria-labelledby="ttl desc">',
        "<title id=\"ttl\">Answer accuracy and latency with and without Sijill</title>",
        '<desc id="desc">LongMemEval-S accuracy, no memory vs the default Sijill config: 4B 16.7 vs 28.8 percent, '
        "8B 16.7 vs 35.6. Median time per answer for 8B, no memory vs memory tools, earlier run: "
        "LongMemEval 23.0 vs 9.3 seconds, dogfood 40.9 vs 8.0.</desc>",
        "<style>",
        ".t{font-size:15px;font-weight:600;fill:#191919}.s,.a{font-size:12px;fill:#666}"
        ".v{font-size:11px;fill:#191919}.g{stroke:#e5e5e5;stroke-width:1}.ax{stroke:#bdbdbd;stroke-width:1}"
        ".b0{fill:#8c8c8c}.b1{fill:#257de0}",
        "@media (prefers-color-scheme: dark){.t,.v{fill:#efefef}.s,.a{fill:#9c9c9c}"
        ".g{stroke:#333}.ax{stroke:#555}.b0{fill:#6e6e6e}.b1{fill:#338ced}}",
        "</style>",
        # Legend
        '<rect x="0" y="8" width="12" height="12" rx="2" class="b0"/>',
        '<text x="18" y="18" class="a">No memory (newest history that fits in 16k context)</text>',
        '<rect x="360" y="8" width="12" height="12" rx="2" class="b1"/>',
        '<text x="378" y="18" class="a">With Sijill</text>',
    ]
    parts += panel(0, 400, "Answer accuracy, LongMemEval-S", "Higher is better · default config", ACCURACY, 40, [0, 10, 20, 30, 40],
                   lambda v: f"{v:g}%")
    parts += panel(470, 350, "Median time per answer, Qwen3-8B", "Lower is better · memory tools only, earlier run", LATENCY, 45, [0, 15, 30, 45],
                   lambda v: f"{v:g} s")
    parts.append(
        f'<text x="0" y="{H - 8}" class="a">Local Qwen3 models (Q4_K_M) on llama.cpp; '
        "LongMemEval-S, 60 questions; dogfood, 53 questions. Judge: Qwen3-8B. Details in eval/results.</text>"
    )
    parts.append("</svg>")
    out = Path(__file__).with_name("memory-vs-no-memory.svg")
    out.write_text("\n".join(parts) + "\n")
    print(out)


if __name__ == "__main__":
    main()
