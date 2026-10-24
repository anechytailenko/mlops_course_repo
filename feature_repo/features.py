"""Feast definitions for the feast CLI (feast plan, feast ui): the same objects make feast-apply
registers, built by news.features.definitions from configs/section_map.yaml (design 5.3; plan 6.1)."""

from news.features.author_stats import SECTION_MAP_PATH
from news.features.definitions import definitions
from news.sections import SectionMap

author, author_stats_source, author_stats, section_classifier_v1 = definitions(SectionMap.load(SECTION_MAP_PATH).classes)
