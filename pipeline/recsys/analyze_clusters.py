#!/usr/bin/env python3
"""Comprehensive comparison of cluster quality across models.

Usage:
    python analyze_clusters.py file1.csv file2.csv [file3.csv ...]
    python analyze_clusters.py output/*_enriched.csv
"""

import csv
import os
import sys
from collections import Counter, defaultdict


def load_clusters(path: str) -> dict[int, list[dict]]:
    clusters: dict[int, list[dict]] = defaultdict(list)
    with open(path, newline="", encoding="utf-8") as f:
        reader = csv.DictReader(f)
        for row in reader:
            cid = int(row["cluster_id"])
            # Parse numeric fields
            row["_avg_score"] = float(row["average_score"]) if row["average_score"] else None
            row["_popularity"] = int(float(row["popularity"])) if row["popularity"] else None
            row["_season_year"] = int(float(row["season_year"])) if row["season_year"] else None
            row["_episodes"] = int(float(row["episodes"])) if row["episodes"] else None
            row["_genres"] = [g.strip() for g in row["genres"].split(",")] if row["genres"] else []
            row["_format"] = row["format"] if row["format"] else None
            clusters[cid].append(row)
    return dict(clusters)


def characterize_cluster(items: list[dict]) -> dict:
    """Compute stats and characterization for a cluster."""
    n = len(items)

    # Scores
    scores = [it["_avg_score"] for it in items if it["_avg_score"] is not None]
    avg_score = sum(scores) / len(scores) if scores else None
    score_coverage = len(scores) / n if n > 0 else 0

    # Popularity
    pops = [it["_popularity"] for it in items if it["_popularity"] is not None]
    avg_pop = sum(pops) / len(pops) if pops else None
    median_pop = sorted(pops)[len(pops) // 2] if pops else None
    low_pop_count = sum(1 for p in pops if p < 500)
    low_pop_frac = low_pop_count / n if n > 0 else 0

    # Years
    years = [it["_season_year"] for it in items if it["_season_year"] is not None]
    avg_year = sum(years) / len(years) if years else None
    min_year = min(years) if years else None
    max_year = max(years) if years else None

    # Dominant era
    era = None
    if avg_year:
        if avg_year < 1990:
            era = "pre-90s"
        elif avg_year < 2000:
            era = "90s"
        elif avg_year < 2010:
            era = "2000s"
        elif avg_year < 2018:
            era = "2010s"
        else:
            era = "late-2010s/2020s"

    # Genres
    genre_counter = Counter()
    for it in items:
        for g in it["_genres"]:
            if g:
                genre_counter[g] += 1
    top_genres = genre_counter.most_common(5)
    dominant_genre = top_genres[0][0] if top_genres else "N/A"
    # Genre concentration: what fraction of items have the top genre
    genre_concentration = top_genres[0][1] / n if top_genres else 0

    # Formats
    fmt_counter = Counter()
    for it in items:
        if it["_format"]:
            fmt_counter[it["_format"]] += 1
    top_format = fmt_counter.most_common(1)[0] if fmt_counter else ("N/A", 0)
    format_concentration = top_format[1] / n if n > 0 else 0

    # Quality tier
    quality_tier = "unknown"
    if avg_score is not None:
        if avg_score >= 78:
            quality_tier = "high"
        elif avg_score >= 68:
            quality_tier = "mid"
        elif avg_score >= 55:
            quality_tier = "low"
        else:
            quality_tier = "very-low"

    # Popularity tier
    pop_tier = "unknown"
    if median_pop is not None:
        if median_pop >= 50000:
            pop_tier = "mainstream"
        elif median_pop >= 10000:
            pop_tier = "popular"
        elif median_pop >= 2000:
            pop_tier = "niche"
        elif median_pop >= 500:
            pop_tier = "obscure"
        else:
            pop_tier = "ultra-obscure"

    # Missing scores
    missing_score_frac = 1 - score_coverage

    # Thematic coherence heuristic:
    # High if top genre covers >60% AND format concentration >60%
    coherence = "coherent"
    if genre_concentration < 0.3 or (not top_genres):
        coherence = "incoherent"
    elif genre_concentration < 0.5:
        coherence = "mixed"

    # Detect specific themes
    theme_tags = []
    genre_set = set(g for g, _ in top_genres)

    if "Action" in genre_set and "Fantasy" in genre_set and ("Adventure" in genre_set or "Supernatural" in genre_set):
        theme_tags.append("battle/adventure")
    if "Romance" in genre_set and genre_concentration > 0.4:
        theme_tags.append("romance")
    if "Comedy" in genre_set and genre_concentration > 0.5:
        theme_tags.append("comedy")
    if "Sports" in genre_set:
        theme_tags.append("sports")
    if "Mecha" in genre_set:
        theme_tags.append("mecha")
    if "Music" in genre_set:
        theme_tags.append("music")
    if "Horror" in genre_set:
        theme_tags.append("horror")
    if "Ecchi" in genre_set:
        theme_tags.append("ecchi")
    if "Hentai" in genre_set:
        theme_tags.append("hentai")
    if "Mahou Shoujo" in genre_set:
        theme_tags.append("mahou shoujo")
    if "Sci-Fi" in genre_set and ("Mecha" in genre_set or "Action" in genre_set):
        theme_tags.append("sci-fi action")
    if "Slice of Life" in genre_set:
        theme_tags.append("slice of life")
    if "Supernatural" in genre_set and "Mystery" in genre_set:
        theme_tags.append("supernatural mystery")
    if "Drama" in genre_set and genre_counter.get("Drama", 0) / n > 0.5:
        theme_tags.append("drama-heavy")
    if "Psychological" in genre_set:
        theme_tags.append("psychological")

    # Format-based tags
    if top_format[0] == "MOVIE" and format_concentration > 0.5:
        theme_tags.append("movies")
    if top_format[0] == "MUSIC" and format_concentration > 0.3:
        theme_tags.append("music videos")
    if top_format[0] == "ONA" and format_concentration > 0.5:
        theme_tags.append("ONAs")
    if top_format[0] in ("OVA", "SPECIAL") and format_concentration > 0.5:
        theme_tags.append("OVA/specials")

    # Era tags
    if era == "pre-90s" or era == "90s":
        theme_tags.append("classic/retro")
    if era == "late-2010s/2020s":
        theme_tags.append("modern")

    # Build one-line summary
    genre_str = "/".join(g for g, _ in top_genres[:3]) if top_genres else "no-genre"
    score_str = f"avg={avg_score:.0f}" if avg_score else "no-scores"
    pop_str = f"medPop={median_pop}" if median_pop else "no-pop"
    theme_str = ", ".join(theme_tags) if theme_tags else "generic"

    summary = f"{era or '??'} {pop_tier} {top_format[0]} {genre_str} [{theme_str}] ({score_str}, {pop_str}, n={n})"

    # Junk cluster detection
    is_junk = (low_pop_frac > 0.6 and missing_score_frac > 0.3) or (pop_tier == "ultra-obscure" and missing_score_frac > 0.4)

    return {
        "n": n,
        "avg_score": avg_score,
        "score_coverage": score_coverage,
        "avg_pop": avg_pop,
        "median_pop": median_pop,
        "low_pop_frac": low_pop_frac,
        "missing_score_frac": missing_score_frac,
        "avg_year": avg_year,
        "era": era,
        "top_genres": top_genres,
        "dominant_genre": dominant_genre,
        "genre_concentration": genre_concentration,
        "top_format": top_format,
        "format_concentration": format_concentration,
        "quality_tier": quality_tier,
        "pop_tier": pop_tier,
        "coherence": coherence,
        "theme_tags": theme_tags,
        "summary": summary,
        "is_junk": is_junk,
        "theme_str": ", ".join(theme_tags) if theme_tags else "generic",
    }


def find_duplicate_themes(cluster_stats: dict[int, dict]) -> list[tuple[int, int, str]]:
    """Find pairs of clusters with very similar theme profiles."""
    dupes = []
    cids = sorted(cluster_stats.keys())
    for i, c1 in enumerate(cids):
        for c2 in cids[i + 1:]:
            s1 = cluster_stats[c1]
            s2 = cluster_stats[c2]
            # Same era, same pop tier, same dominant genre, similar coherence
            if (s1["era"] == s2["era"]
                    and s1["pop_tier"] == s2["pop_tier"]
                    and s1["dominant_genre"] == s2["dominant_genre"]
                    and s1["coherence"] == s2["coherence"]
                    and s1["top_format"][0] == s2["top_format"][0]):
                # Check genre overlap
                g1 = set(g for g, _ in s1["top_genres"][:3])
                g2 = set(g for g, _ in s2["top_genres"][:3])
                overlap = len(g1 & g2)
                if overlap >= 2:
                    reason = f"both {s1['era']} {s1['pop_tier']} {s1['dominant_genre']} {s1['top_format'][0]}"
                    dupes.append((c1, c2, reason))
    return dupes


def print_section(title: str):
    print(f"\n{'=' * 80}")
    print(f"  {title}")
    print(f"{'=' * 80}\n")


def report_set(name: str, clusters: dict[int, list[dict]]):
    print_section(f"{name} — CLUSTER ANALYSIS ({len(clusters)} clusters)")

    stats = {}
    for cid in sorted(clusters.keys()):
        stats[cid] = characterize_cluster(clusters[cid])

    # Categorize clusters
    well_themed = []
    mixed = []
    incoherent = []
    junk = []

    for cid in sorted(stats.keys()):
        s = stats[cid]
        if s["is_junk"]:
            junk.append(cid)
        elif s["coherence"] == "coherent" and len(s["theme_tags"]) >= 1:
            well_themed.append(cid)
        elif s["coherence"] == "mixed":
            mixed.append(cid)
        else:
            incoherent.append(cid)

    # Print well-themed
    print(f"--- WELL-THEMED CLUSTERS ({len(well_themed)}) ---")
    for cid in well_themed:
        print(f"  Cluster {cid:3d}: {stats[cid]['summary']}")

    print(f"\n--- MIXED CLUSTERS ({len(mixed)}) ---")
    for cid in mixed:
        print(f"  Cluster {cid:3d}: {stats[cid]['summary']}")

    print(f"\n--- INCOHERENT CLUSTERS ({len(incoherent)}) ---")
    for cid in incoherent:
        print(f"  Cluster {cid:3d}: {stats[cid]['summary']}")

    print(f"\n--- JUNK/OBSCURE CLUSTERS ({len(junk)}) ---")
    for cid in junk:
        print(f"  Cluster {cid:3d}: {stats[cid]['summary']}")

    # Duplicate detection
    dupes = find_duplicate_themes(stats)
    print(f"\n--- POTENTIAL DUPLICATE THEMES ({len(dupes)} pairs) ---")
    for c1, c2, reason in dupes:
        print(f"  Clusters {c1} & {c2}: {reason}")
        print(f"    {c1}: {stats[c1]['summary']}")
        print(f"    {c2}: {stats[c2]['summary']}")

    # Aggregate stats
    print(f"\n--- AGGREGATE STATS ---")
    total_items = sum(s["n"] for s in stats.values())
    junk_items = sum(stats[c]["n"] for c in junk)
    avg_cluster_size = total_items / len(stats) if stats else 0
    sizes = sorted(s["n"] for s in stats.values())

    print(f"  Total items: {total_items}")
    print(f"  Clusters: {len(stats)}")
    print(f"  Avg cluster size: {avg_cluster_size:.1f}")
    print(f"  Size range: {sizes[0]} - {sizes[-1]}")
    print(f"  Size median: {sizes[len(sizes)//2]}")
    print(f"  Well-themed: {len(well_themed)} ({len(well_themed)/len(stats)*100:.1f}%)")
    print(f"  Mixed: {len(mixed)} ({len(mixed)/len(stats)*100:.1f}%)")
    print(f"  Incoherent: {len(incoherent)} ({len(incoherent)/len(stats)*100:.1f}%)")
    print(f"  Junk/obscure: {len(junk)} ({len(junk)/len(stats)*100:.1f}%)")
    print(f"  Junk items: {junk_items} ({junk_items/total_items*100:.1f}% of all items)")
    print(f"  Duplicate theme pairs: {len(dupes)}")

    # Theme diversity
    all_themes = Counter()
    for s in stats.values():
        for t in s["theme_tags"]:
            all_themes[t] += 1
    print(f"\n--- THEME FREQUENCY ---")
    for theme, count in all_themes.most_common():
        print(f"  {theme}: {count} clusters")

    # Pop tier distribution
    pop_tiers = Counter(s["pop_tier"] for s in stats.values())
    print(f"\n--- POPULARITY TIER DISTRIBUTION ---")
    for tier in ["mainstream", "popular", "niche", "obscure", "ultra-obscure", "unknown"]:
        if tier in pop_tiers:
            print(f"  {tier}: {pop_tiers[tier]} clusters")

    # Quality tier distribution
    q_tiers = Counter(s["quality_tier"] for s in stats.values())
    print(f"\n--- QUALITY TIER DISTRIBUTION ---")
    for tier in ["high", "mid", "low", "very-low", "unknown"]:
        if tier in q_tiers:
            print(f"  {tier}: {q_tiers[tier]} clusters")

    # Era distribution
    era_dist = Counter(s["era"] for s in stats.values())
    print(f"\n--- ERA DISTRIBUTION ---")
    for era_val in ["pre-90s", "90s", "2000s", "2010s", "late-2010s/2020s", None]:
        key = era_val if era_val else None
        if key in era_dist:
            print(f"  {key or 'unknown'}: {era_dist[key]} clusters")

    # Format distribution
    fmt_dist = Counter(s["top_format"][0] for s in stats.values())
    print(f"\n--- DOMINANT FORMAT DISTRIBUTION ---")
    for fmt, count in fmt_dist.most_common():
        print(f"  {fmt}: {count} clusters")

    return stats


def name_from_path(path: str) -> str:
    """Derive a short display name from a file path."""
    base = os.path.splitext(os.path.basename(path))[0]
    return base.replace("_enriched", "").replace("_clusters", "").replace("_", " ").title()


def count_cat(stats):
    counts = {"well_themed": 0, "mixed": 0, "incoherent": 0, "junk": 0}
    for s in stats.values():
        if s["is_junk"]:
            counts["junk"] += 1
        elif s["coherence"] == "coherent" and len(s["theme_tags"]) >= 1:
            counts["well_themed"] += 1
        elif s["coherence"] == "mixed":
            counts["mixed"] += 1
        else:
            counts["incoherent"] += 1
    return counts


def quality_score(cats):
    return cats["well_themed"] * 3 + cats["mixed"] * 1 - cats["junk"] * 2 - cats["incoherent"] * 1


def compare(all_results: list[tuple[str, dict]]):
    """Print a comparison table across all models."""
    print_section(f"COMPARATIVE VERDICT ({len(all_results)} models)")

    col_width = max(len(name) for name, _ in all_results) + 2
    header = f"{'Metric':<35}" + "".join(f"{name:>{col_width}}" for name, _ in all_results)
    print(header)
    print("-" * len(header))

    cats = [(name, count_cat(stats)) for name, stats in all_results]

    def row(label, fn):
        vals = "".join(f"{fn(name, stats):>{col_width}}" for name, stats in all_results)
        print(f"{label:<35}{vals}")

    row("Total clusters", lambda n, s: str(len(s)))
    row("Total items", lambda n, s: str(sum(v["n"] for v in s.values())))
    row("Well-themed", lambda n, s: str(count_cat(s)["well_themed"]))
    row("Mixed", lambda n, s: str(count_cat(s)["mixed"]))
    row("Incoherent", lambda n, s: str(count_cat(s)["incoherent"]))
    row("Junk/obscure", lambda n, s: str(count_cat(s)["junk"]))

    def unique_themes(stats):
        t = set()
        for s in stats.values():
            t.update(s["theme_tags"])
        return t

    row("Unique themes", lambda n, s: str(len(unique_themes(s))))
    row("Duplicate theme pairs", lambda n, s: str(len(find_duplicate_themes(s))))
    row("Avg genre concentration", lambda n, s: f"{sum(v['genre_concentration'] for v in s.values()) / len(s):.3f}")
    row("Avg score coverage", lambda n, s: f"{sum(v['score_coverage'] for v in s.values()) / len(s):.3f}")

    def junk_pct(stats):
        total = sum(v["n"] for v in stats.values())
        junk = sum(v["n"] for v in stats.values() if v["is_junk"])
        return f"{junk / total * 100:.1f}%" if total else "N/A"

    row("Junk items %", lambda n, s: junk_pct(s))

    # Composite scores and ranking
    scores = [(name, quality_score(count_cat(stats))) for name, stats in all_results]
    scores.sort(key=lambda x: x[1], reverse=True)

    print(f"\nComposite quality score (well*3 + mixed*1 - junk*2 - incoherent*1):")
    for rank, (name, score) in enumerate(scores, 1):
        marker = " <-- best" if rank == 1 else ""
        print(f"  {rank}. {name}: {score}{marker}")

    # Theme coverage per model
    print(f"\nTheme coverage:")
    for name, stats in all_results:
        themes = unique_themes(stats)
        print(f"  {name}: {sorted(themes)}")


def main():
    if len(sys.argv) < 2:
        print(__doc__)
        print("Available enriched files in output/:")
        output_dir = os.path.join(os.path.dirname(__file__), "output")
        for f in sorted(os.listdir(output_dir)):
            if f.endswith("_enriched.csv"):
                print(f"  {os.path.join(output_dir, f)}")
        sys.exit(1)

    paths = sys.argv[1:]
    all_results = []

    for path in paths:
        name = name_from_path(path)
        print(f"Loading {name} from {path}...")
        clusters = load_clusters(path)
        print(f"  {len(clusters)} clusters, {sum(len(v) for v in clusters.values())} items")
        stats = report_set(name, clusters)
        all_results.append((name, stats))

    if len(all_results) >= 2:
        compare(all_results)


if __name__ == "__main__":
    main()
