"""Change data capture from the WAL of database newsroom (design 5.2, CDC; lab-2 plan, step 5).

lsn: WAL positions; slot: the replication slot lake_cdc (create, peek, advance, lag, drop);
pgoutput: the lossless decoder of the slot messages into ChangeRecords;
role: the read-only role lake_cdc the pipeline logs in as. Run python -m news.cdc for the CLI.
"""

from news.cdc.lsn import Lsn
from news.cdc.pgoutput import ChangeRecord, DecodeError, PgOutputDecoder
from news.cdc.role import CdcRole
from news.cdc.slot import ReplicationSlot, SlotMissingError, SlotState, WalMessage

__all__ = ["CdcRole", "ChangeRecord", "DecodeError", "Lsn", "PgOutputDecoder", "ReplicationSlot", "SlotMissingError", "SlotState", "WalMessage"]
