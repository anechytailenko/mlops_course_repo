"""Unit tests of news.cdc.lsn: the text form of PostgreSQL, ordering and distance."""

import pytest

from news.cdc.lsn import Lsn


def test_parse_and_print_round_trip() -> None:
    """"16/B374D848" is 0x16 << 32 | 0xB374D848 and prints back the same way."""
    lsn = Lsn.parse("16/B374D848")
    assert lsn.value == (0x16 << 32) | 0xB374D848
    assert str(lsn) == "16/B374D848"


def test_order_is_numeric_not_textual() -> None:
    """As text "9/0" sorts after "10/0"; as positions it is earlier."""
    assert sorted(["10/0", "9/0"]) == ["10/0", "9/0"]
    assert Lsn.parse("9/0") < Lsn.parse("10/0")
    assert max(Lsn.parse("0/FF"), Lsn.parse("0/100")) == Lsn.parse("0/100")


def test_difference_is_bytes_of_wal() -> None:
    """Subtracting two positions gives the bytes between them, across the high half."""
    assert Lsn.parse("1/0") - Lsn.parse("0/FFFFFFF0") == 16


@pytest.mark.parametrize("text", ["", "0", "/1", "1/", "x/1", "0/100000000"])
def test_rejects_what_is_not_an_lsn(text: str) -> None:
    """Missing halves, non-hex digits and a low half above 32 bits raise ValueError."""
    with pytest.raises(ValueError):
        Lsn.parse(text)
