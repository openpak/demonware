#!/usr/bin/env python3
"""Generate an OpenPak Rewards import JSON for Crash Team Racing Nitro-Fueled
from a Pit Stop skus.tsv file.

Reads a tab-separated skus.tsv (`sku\tprice\titems\tbundle_parts\tname`) and
emits named non-bundle cosmetic items using their decimal CTR catalog item ID
as `game_ref` (matching titles/ctr/rewards.go).

Usage:
    python3 tools/gen_ctr_rewards.py \
        --skus /path/to/skus.tsv \
        --rev switch-1.0.15 \
        --out ctr-rewards-import.json
"""

import argparse
import json
import os
import re
import sys

SLOT_PRICES = {
    "character": (200, "epic"),
    "skin": (200, "epic"),
    "body": (200, "epic"),
    "wheel": (120, "rare"),
    "paint": (80, "rare"),
    "decal": (50, "common"),
    "sticker": (30, "common"),
}


def clean_name(raw_name: str, slot: str) -> str:
    s = re.sub(rf"^{slot}_+", "", raw_name, flags=re.I)
    s = re.sub(r"([a-z0-9])([A-Z])", r"\1 \2", s)
    s = re.sub(r"[_\-]+", " ", s).strip()
    if not s:
        return raw_name[:80]
    return " ".join(w if w.isupper() and len(w) > 1 else w.capitalize() for w in s.split())[:80]


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--skus", required=True, help="Path to CTR skus.tsv")
    ap.add_argument("--rev", default="switch-1.0.15", help="catalog_rev value")
    ap.add_argument("--out", required=True, help="Output Rewards import JSON path")
    args = ap.parse_args()

    items = []
    seen = set()
    counts = {}

    with open(args.skus, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) < 5:
                continue
            sku_id, _wumpa, item_list, bundle_parts, raw_name = parts[0], parts[1], parts[2], parts[3], parts[4].strip()
            if bundle_parts != "-" or not raw_name or item_list == "-":
                continue
            item_ids = [x.strip() for x in item_list.split(",") if x.strip()]
            if len(item_ids) != 1 or not item_ids[0].isdigit():
                continue
            ref = item_ids[0]
            if ref in seen:
                continue
            pref = raw_name.split("_", 1)[0].lower()
            if pref not in SLOT_PRICES:
                continue
            seen.add(ref)
            price, rarity = SLOT_PRICES[pref]
            items.append({
                "slot": pref,
                "game_ref": ref,
                "name": clean_name(raw_name, pref),
                "rarity": rarity,
                "origin": "store",
                "platforms": ["switch"],
                "deliverable": True,
                "price": price,
            })
            counts[pref] = counts.get(pref, 0) + 1

    items.sort(key=lambda x: (x["slot"], int(x["game_ref"])))
    os.makedirs(os.path.dirname(os.path.abspath(args.out)), exist_ok=True)
    with open(args.out, "w", encoding="utf-8") as f:
        json.dump({"catalog_rev": args.rev, "items": items}, f, indent=2)
        f.write("\n")
    print(f"wrote {len(items)} items to {args.out}: {counts}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
