"""Guardian section to Newsroom class: the label of the cold-start corpus and the simulator's answer key
(design 5.1). The table lives in configs/section_map.yaml; this module loads and checks it."""

import hashlib
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from enum import StrEnum
from pathlib import Path
from typing import Any

import yaml

DEFAULT_PATH = Path("configs/section_map.yaml")


class SectionMapError(ValueError):
    """The section map file is inconsistent (unknown class, a section both mapped and excluded, …)."""


class Fate(StrEnum):
    """What happens to an article of a Guardian section: labelled, excluded on purpose, or unknown."""

    MAPPED = "mapped"
    EXCLUDED = "excluded"
    UNMAPPED = "unmapped"


@dataclass(frozen=True)
class SectionMap:
    """Lookup table sectionId -> class. version is the number in the file; digest is the sha256 prefix of
    the file bytes, so two runs with the same version but an edited file can be told apart (MLflow tag)."""

    version: int
    digest: str
    classes: tuple[str, ...]
    mapping: Mapping[str, str]
    excluded: frozenset[str]

    @classmethod
    def load(cls, path: Path = DEFAULT_PATH) -> "SectionMap":
        """Reads and validates the YAML file; raises SectionMapError when it is inconsistent."""
        raw = path.read_bytes()
        return cls.parse(yaml.safe_load(raw), hashlib.sha256(raw).hexdigest()[:12])

    @classmethod
    def parse(cls, data: Mapping[str, Any], digest: str = "") -> "SectionMap":
        """Builds the map from parsed YAML: every mapped value must be a class, classes must be unique,
        and no section may be both mapped and excluded."""
        classes = tuple(data["classes"])
        mapping = dict(data["map"])
        excluded = frozenset(data.get("exclude", []))
        if len(set(classes)) != len(classes):
            raise SectionMapError("classes must be unique")
        unknown = sorted({c for c in mapping.values() if c not in classes})
        if unknown:
            raise SectionMapError(f"mapped to classes that do not exist: {unknown}")
        both = sorted(excluded & mapping.keys())
        if both:
            raise SectionMapError(f"sections both mapped and excluded: {both}")
        empty = sorted(set(classes) - set(mapping.values()))
        if empty:
            raise SectionMapError(f"classes with no Guardian section: {empty}")
        return cls(int(data["version"]), digest, classes, mapping, excluded)

    def label(self, section_id: str) -> str | None:
        """Returns the class of the section, or None when the section is excluded or unmapped."""
        return self.mapping.get(section_id)

    def fate(self, section_id: str) -> Fate:
        """Says whether the section is mapped, excluded on purpose, or unknown to the map."""
        if section_id in self.mapping:
            return Fate.MAPPED
        if section_id in self.excluded:
            return Fate.EXCLUDED
        return Fate.UNMAPPED

    def unmapped_share(self, section_ids: Iterable[str]) -> float:
        """Returns the share of articles (one section id each) the map does not know: the monitoring
        metric "unmapped sections" of design 6.9 (alert above 5%)."""
        ids = list(section_ids)
        return sum(self.fate(s) is Fate.UNMAPPED for s in ids) / len(ids) if ids else 0.0
