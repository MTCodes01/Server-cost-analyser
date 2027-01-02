import logging
import signal
import sys
import time

from config import DB_PATH
from database import init_db
from monitor import DockerMonitor

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(name)s: %(message)s",
)
logger = logging.getLogger("cost_tracker.agent")


def main() -> int:
    init_db(DB_PATH)
    monitor = DockerMonitor(db_path=DB_PATH)
    running = True

    def _handle_signal(signum, _frame):
        nonlocal running
        logger.info("Received signal %s, shutting down agent...", signum)
        running = False
        monitor.stop()

    signal.signal(signal.SIGTERM, _handle_signal)
    signal.signal(signal.SIGINT, _handle_signal)

    monitor.start()
    logger.info("Background cost-agent active (DB: %s).", DB_PATH)

    while running:
        time.sleep(1.0)

    return 0


if __name__ == "__main__":
    sys.exit(main())
