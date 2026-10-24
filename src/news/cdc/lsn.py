"""Log sequence numbers of the PostgreSQL WAL (design 5.2, CDC): parse, compare, subtract.

PostgreSQL prints an LSN as two hexadecimal halves, "16/B374D848"; comparing those strings as text
gives the wrong order ("9/0" > "10/0"), so the pipeline always compares Lsn values instead.
"""

from dataclasses import dataclass
from functools import total_ordering


@total_ordering
@dataclass(frozen=True)
class Lsn:
    """A position in the WAL as one 64-bit number; prints and parses the PostgreSQL text form."""

    value: int

    @classmethod
    def parse(cls, text: str) -> "Lsn":
        """Takes "high/low" in hexadecimal, as pg_lsn prints it; ValueError on anything else."""
        high, sep, low = text.strip().partition("/")
        if not sep or not high or not low:
            raise ValueError(f"not an LSN: {text!r}")
        value = (int(high, 16) << 32) | int(low, 16)
        if int(low, 16) > 0xFFFFFFFF or value.bit_length() > 64:
            raise ValueError(f"LSN out of range: {text!r}")
        return cls(value)

    def __str__(self) -> str:
        """Returns the PostgreSQL text form, e.g. 0/1A2B3C8."""
        return f"{self.value >> 32:X}/{self.value & 0xFFFFFFFF:X}"

    def __lt__(self, other: "Lsn") -> bool:
        """Orders by position in the WAL."""
        return self.value < other.value

    def __sub__(self, other: "Lsn") -> int:
        """Returns the distance in bytes of WAL between two positions."""
        return self.value - other.value
