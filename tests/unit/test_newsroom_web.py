"""Checks of the static demo site services/newsroom-web: its section list and its proxy rules agree
with the rest of the system (design 6.2). The page has no build step, so these file checks are its tests."""

import re
from pathlib import Path

from news.sections import SectionMap

REPO = Path(__file__).resolve().parents[2]
WEB = REPO / "services" / "newsroom-web"


def page() -> str:
    """Returns the HTML of the demo page."""
    return (WEB / "index.html").read_text()


def test_sections_equal_the_nine_classes() -> None:
    """The drop-down offers exactly the classes of the section map, in the same order."""
    options = re.findall(r'<option value="([a-z-]+)">', page())
    assert tuple(options) == SectionMap.load(REPO / "configs" / "section_map.yaml").classes


def test_every_api_path_of_the_page_is_proxied() -> None:
    """Each path the page fetches matches the nginx location that forwards to article-service; nginx
    matches locations against the path without the query string."""
    proxied = re.search(r"location ~ (\S+) \{\s*set \$api http://article-service:8080;", (WEB / "nginx.conf").read_text())
    assert proxied, "no proxy location to article-service"
    paths = set(re.findall(r'"(/(?:auth|articles)[^"]*)"', page()))
    assert paths >= {"/auth/login", "/articles/", "/articles?status=draft&limit=", "/articles/summary"}
    for path in paths:
        assert re.match(proxied.group(1), path.split("?")[0]), path


def test_page_never_renders_article_text_as_html() -> None:
    """Article text reaches the page only through textContent and append, never innerHTML."""
    assert "innerHTML" not in page()
    assert "insertAdjacentHTML" not in page()


def test_simulator_paths_go_to_the_simulator_not_article_service() -> None:
    """The button calls /simulator/publish-all and follows /simulator/jobs/current; nginx sends the
    whole /simulator/ prefix to newsroom-simulator, so the Guardian answer key never passes through
    article-service."""
    conf = (WEB / "nginx.conf").read_text()
    for path in ("/simulator/publish-all", "/simulator/jobs/current", "/simulator/corpus/update", "/simulator/status", "/simulator/oltp/sync", "/simulator/oltp/init",
                 "/simulator/lakehouse/init", "/simulator/lakehouse/status"):
        assert f'"{path}"' in page(), path
    assert re.search(r"location /simulator/ \{\s*set \$simulator http://newsroom-simulator:8000;", conf)


def test_every_job_button_is_locked_while_a_job_runs() -> None:
    """newsroom-simulator runs one job at a time, so the page disables every button that starts one
    while a job runs; each such button is in JOB_BUTTONS and exists on the page."""
    listed = re.search(r"const JOB_BUTTONS = \[([^\]]*)\]", page())
    assert listed, "no JOB_BUTTONS"
    ids = set(re.findall(r'"([a-z-]+)"', listed.group(1)))
    assert ids == {"update-corpus", "sync-oltp", "init-oltp", "init-lakehouse", "publish-all"}
    for button in ids:
        assert f'id="{button}"' in page(), button


def test_the_section_of_an_article_older_than_24_hours_cannot_be_changed() -> None:
    """The page hides the section picker once the label is final (design F4), with the same 24 h as
    newsroom.LabelFinalAfter of article-service, which refuses the change anyway (409)."""
    go = (REPO / "services/article-service/internal/newsroom/transitions.go").read_text()
    assert "const LabelFinalAfter = 24 * time.Hour" in go
    assert "const LABEL_FINAL_AFTER_MS = 24 * 3600 * 1000;" in page()
    final_branch = page().split("if (sectionFinal(a)) {")[1].split("const select")[0]
    assert "sectionSelect" not in final_branch and "section final" in final_branch
