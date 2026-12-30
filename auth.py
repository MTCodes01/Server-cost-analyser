import functools
import hmac
import logging
import secrets
import sys
import time
from typing import Optional, Tuple

import bcrypt
from flask import current_app, jsonify, redirect, request, session, url_for

from config import ADMIN_PASSWORD, ADMIN_USERNAME, DB_PATH, SESSION_TIMEOUT
from database import get_connection, init_db

logger = logging.getLogger("cost_tracker.auth")

LOGIN_WINDOW_SECONDS = 300  # 5 minutes
LOGIN_MAX_FAILURES = 5


def hash_password(plaintext: str) -> str:
    """Hash a password using bcrypt."""
    salt = bcrypt.gensalt(rounds=12)
    return bcrypt.hashpw(plaintext.encode("utf-8"), salt).decode("utf-8")


def verify_password(plaintext: str, password_hash: str) -> bool:
    """Verify a plaintext password against a bcrypt hash in constant time."""
    if not plaintext or not password_hash:
        return False
    try:
        return bcrypt.checkpw(plaintext.encode("utf-8"), password_hash.encode("utf-8"))
    except Exception:
        return False


def sync_admin_credentials(
    db_path: str = DB_PATH,
    username: Optional[str] = None,
    password: Optional[str] = None,
) -> bool:
    """
    Sync administrator credentials from environment variables into SQLite as a bcrypt hash.
    Never stores plaintext passwords.
    """
    user = (username if username is not None else ADMIN_USERNAME).strip()
    pwd = password if password is not None else ADMIN_PASSWORD
    if not user or not pwd:
        return False

    now = int(time.time())
    with get_connection(db_path) as conn:
        existing = conn.execute(
            "SELECT id, username, password_hash FROM admin_users WHERE username = ?",
            (user,),
        ).fetchone()
        if existing:
            if verify_password(pwd, existing["password_hash"]):
                return False
            new_hash = hash_password(pwd)
            conn.execute(
                "UPDATE admin_users SET password_hash = ?, updated_at = ? WHERE id = ?",
                (new_hash, now, existing["id"]),
            )
            logger.info("Updated hashed password for admin user '%s'.", user)
            return True

        new_hash = hash_password(pwd)
        conn.execute(
            "INSERT INTO admin_users (username, password_hash, updated_at) VALUES (?, ?, ?)",
            (user, new_hash, now),
        )
        logger.info("Provisioned admin user '%s' with bcrypt password hash.", user)
        return True


def authenticate_admin(username: str, password: str, db_path: str = DB_PATH) -> bool:
    """Validate username and password against admin_users."""
    if not username or not password:
        return False
    with get_connection(db_path) as conn:
        row = conn.execute(
            "SELECT username, password_hash FROM admin_users WHERE username = ?",
            (username.strip(),),
        ).fetchone()
    if not row:
        # Constant-time dummy check to mitigate user enumeration timing
        bcrypt.checkpw(b"dummy", bcrypt.hashpw(b"other", bcrypt.gensalt(rounds=4)))
        return False
    return verify_password(password, row["password_hash"])


def get_client_ip() -> str:
    """Extract client IP safely (respecting single reverse proxy X-Forwarded-For if present)."""
    xff = request.headers.get("X-Forwarded-For", "").strip()
    if xff:
        return xff.split(",")[0].strip()[:64]
    return (request.remote_addr or "unknown")[:64]


def check_login_rate_limit(ip_address: str, db_path: str = DB_PATH) -> Tuple[bool, int]:
    """
    Check if IP is rate-limited due to failed login attempts.
    Returns (allowed, retry_after_seconds).
    """
    now = int(time.time())
    cutoff = now - LOGIN_WINDOW_SECONDS
    with get_connection(db_path) as conn:
        rows = conn.execute(
            """
            SELECT timestamp FROM auth_attempts
            WHERE ip_address = ? AND success = 0 AND timestamp >= ?
            ORDER BY timestamp ASC
            """,
            (ip_address, cutoff),
        ).fetchall()
    if len(rows) >= LOGIN_MAX_FAILURES:
        oldest = int(rows[0]["timestamp"])
        retry_after = max(1, (oldest + LOGIN_WINDOW_SECONDS) - now)
        return False, retry_after
    return True, 0


def record_auth_attempt(ip_address: str, success: bool, db_path: str = DB_PATH) -> None:
    now = int(time.time())
    with get_connection(db_path) as conn:
        if success:
            conn.execute("DELETE FROM auth_attempts WHERE ip_address = ? AND success = 0", (ip_address,))
        conn.execute(
            "INSERT INTO auth_attempts (ip_address, timestamp, success) VALUES (?, ?, ?)",
            (ip_address, now, 1 if success else 0),
        )
        # Prune old attempts (> 24h)
        conn.execute("DELETE FROM auth_attempts WHERE timestamp < ?", (now - 86400,))


def login_admin_session(username: str) -> None:
    """Prevent session fixation by clearing old session and issuing fresh CSRF token."""
    session.clear()
    session.permanent = True
    session["admin_user"] = username
    session["login_at"] = int(time.time())
    session["csrf_token"] = secrets.token_urlsafe(32)


def logout_admin_session() -> None:
    session.clear()


def is_authenticated_session(timeout_seconds: Optional[int] = None) -> bool:
    user = session.get("admin_user")
    login_at = session.get("login_at")
    if not user or not login_at:
        return False
    timeout = timeout_seconds if timeout_seconds is not None else int(
        current_app.config.get("SESSION_TIMEOUT", SESSION_TIMEOUT)
    )
    if (int(time.time()) - int(login_at)) > timeout:
        session.clear()
        return False
    return True


def get_csrf_token() -> str:
    token = session.get("csrf_token")
    if not token:
        token = secrets.token_urlsafe(32)
        session["csrf_token"] = token
    return token


def validate_csrf_token() -> bool:
    expected = session.get("csrf_token")
    if not expected:
        return False
    provided = request.headers.get("X-CSRF-Token") or request.form.get("_csrf_token") or ""
    return hmac.compare_digest(str(expected), str(provided))


def login_required(fn):
    """Protect browser pages and internal admin APIs."""
    @functools.wraps(fn)
    def wrapper(*args, **kwargs):
        if not is_authenticated_session():
            if request.path.startswith("/api/"):
                return jsonify({"error": "Authentication required"}), 401
            return redirect(url_for("page_login", next=request.path))
        return fn(*args, **kwargs)

    return wrapper


if __name__ == "__main__":
    if len(sys.argv) >= 2 and sys.argv[1] == "sync-admin":
        init_db(DB_PATH)
        changed = sync_admin_credentials(DB_PATH)
        print("Admin credentials synced." if changed else "Admin credentials already up to date (or ADMIN_PASSWORD not set).")
    else:
        print("Usage: python auth.py sync-admin")
