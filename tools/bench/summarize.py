import re
import statistics
import sys
from pathlib import Path

WORKLOADS = ["put-4KiB", "get-4KiB", "put-1MiB", "get-1MiB", "put-64MiB", "get-64MiB", "list-1KiB"]
TARGETS = ["hangar", "rustfs", "minio"]
MEMORY_METRICS = [("RSS", "mem"), ("anon", "anon")]
CHALLENGER = "hangar"
BASELINE = "rustfs"

AVERAGE = re.compile(r"\* Average: (?:([\d.]+) MiB/s, )?([\d.]+) (?:obj|ops)/s(?:, (\d+) errors)?")
LATENCY = re.compile(r"\* Reqs: Avg: [\d.]+ms, 50%: ([\d.]+)ms, 90%: [\d.]+ms, 99%: ([\d.]+)ms")


def read_text(path: Path) -> str:
    return path.read_text().strip() if path.exists() else ""


def round_dirs(out: Path) -> list[Path]:
    rounds = sorted(p for p in out.glob("r*") if p.is_dir() and p.name[1:].isdigit())
    return rounds or [out]


def parse_report(path: Path) -> dict | None:
    text = read_text(path)
    report = text.split("Report:", 1)[1] if "Report:" in text else ""
    average = AVERAGE.search(report)
    if not average:
        return None

    latency = LATENCY.search(report)
    throughput = float(average.group(1) or average.group(2))
    return {
        "throughput": throughput,
        "unit": "MiB/s" if average.group(1) else "ops/s",
        "errors": int(average.group(3) or 0),
        "p50": float(latency.group(1)) if latency else None,
        "p99": float(latency.group(2)) if latency else None,
    }


def peak(path: Path) -> float | None:
    values = [float(v) for v in read_text(path).split() if v.replace(".", "", 1).isdigit()]
    return max(values) if values else None


def median_or_none(values: list[float | None]) -> float | None:
    present = [v for v in values if v is not None]
    return statistics.median(present) if present else None


def spread_pct(values: list[float]) -> float:
    if len(values) < 2:
        return 0.0
    mid = statistics.median(values)
    return (max(values) - min(values)) / mid * 100 if mid else 0.0


def aggregate(rounds: list[Path], target: str, workload: str) -> dict | None:
    reports = [r for r in (parse_report(d / f"{target}-{workload}.txt") for d in rounds) if r]
    if not reports:
        return None

    throughputs = [r["throughput"] for r in reports]
    return {
        "throughput": statistics.median(throughputs),
        "spread": spread_pct(throughputs),
        "unit": reports[0]["unit"],
        "errors": sum(r["errors"] for r in reports),
        "p50": median_or_none([r["p50"] for r in reports]),
        "p99": median_or_none([r["p99"] for r in reports]),
        "samples": len(reports),
    }


def format_cell(result: dict | None) -> str:
    if result is None:
        return "no result"

    cell = f"{result['throughput']:.1f} {result['unit']} ±{result['spread'] / 2:.0f}%"
    if result["p50"] is not None:
        cell += f" · p50 {result['p50']:.1f} · p99 {result['p99']:.1f} ms"
    if result["errors"]:
        cell += f" · {result['errors']} errors"
    return cell


def verdict(challenger: dict | None, baseline: dict | None) -> str:
    if challenger is None or baseline is None:
        return "-"

    delta = (challenger["throughput"] - baseline["throughput"]) / baseline["throughput"] * 100
    noise = max(challenger["spread"], baseline["spread"], 5.0)
    if abs(delta) <= noise:
        return f"≈ ({delta:+.0f}%, noise {noise:.0f}%)"
    return f"{'win' if delta > 0 else 'LOSS'} {delta:+.0f}%"


def memory_row(rounds: list[Path], target: str, name: str) -> str:
    value = median_or_none([peak(d / name) for d in rounds])
    return "-" if value is None else f"{value:.0f}"


def idle_value(rounds: list[Path], name: str, decimals: int) -> str:
    values = []
    for d in [rounds[0].parent, *rounds]:
        text = read_text(d / name)
        if text.replace(".", "", 1).isdigit():
            values.append(float(text))
    value = median_or_none(values)
    return "-" if value is None else f"{value:.{decimals}f}"


def image_size(out: Path, rounds: list[Path], target: str) -> int:
    for d in [out, *rounds]:
        text = read_text(d / f"{target}.image")
        if text.isdigit():
            return int(text)
    return 0


def idle_row(rounds: list[Path], target: str, suffix: str) -> str:
    return idle_value(rounds, f"{target}.idle-{suffix}", 1)


def main(out: Path) -> None:
    rounds = round_dirs(out)
    present = [t for t in TARGETS if any((d / f"{t}.image").exists() for d in [out, *rounds])]
    compare = CHALLENGER in present and BASELINE in present

    host = read_text(out / "host.txt")
    if host:
        print("```")
        print(host)
        print("```")
        print()

    header = ["workload", *present] + ([f"verdict vs {BASELINE}"] if compare else [])
    print("| " + " | ".join(header) + " |")
    print("|---" * len(header) + "|")
    for workload in WORKLOADS:
        results = {t: aggregate(rounds, t, workload) for t in present}
        cells = [format_cell(results[t]) for t in present]
        if compare:
            cells.append(verdict(results[CHALLENGER], results[BASELINE]))
        print(f"| {workload} | " + " | ".join(cells) + " |")

    print()
    print(f"Median of {len(rounds)} round(s); ±x% is half the min-max spread; ≈ means the gap is within noise.")
    print()

    print("| footprint | " + " | ".join(present) + " |")
    print("|---" * (len(present) + 1) + "|")
    print("| image size (MB) | " + " | ".join(f"{image_size(out, rounds, t) / 1e6:.1f}" for t in present) + " |")
    print("| startup to first response (s) | " + " | ".join(idle_value(rounds, f"{t}.startup", 2) for t in present) + " |")
    for label, suffix in MEMORY_METRICS:
        print(f"| idle {label} (MiB) | " + " | ".join(idle_row(rounds, t, suffix) for t in present) + " |")
        for workload in WORKLOADS:
            print(f"| peak {label} {workload} (MiB) | " + " | ".join(memory_row(rounds, t, f"{t}-{workload}.{suffix}") for t in present) + " |")


    disk = out / "disk"
    if disk.is_dir():
        print()
        print(f"Disk used after upload ({read_text(disk / 'dataset.txt')}):")
        print()
        print("| disk | " + " | ".join(present) + " |")
        print("|---" * (len(present) + 1) + "|")
        cells = []
        for t in present:
            kib = read_text(disk / f"{t}.kib")
            cells.append(f"{int(kib) / 1024:.0f} MiB" if kib.lstrip("-").isdigit() else "-")
        print("| volume growth | " + " | ".join(cells) + " |")


if __name__ == "__main__":
    main(Path(sys.argv[1]))
