"""Download input with run-scoped credentials. Never print HTTP errors."""

import json
import os
import re
import secrets
import signal
import struct
import sys
import time
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


class Expired(Exception):
    pass


def expire(_signum, _frame):
    raise Expired()


def timed(deadline, fn):
    left = deadline - time.monotonic()
    if left <= 0:
        raise Expired()
    signal.setitimer(signal.ITIMER_REAL, left)
    try:
        return fn()
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)


class TooLarge(Exception):
    pass


class Telegram:
    def __init__(self):
        self.base = os.environ["TELEGRAM_BOT_API_URL"].rstrip("/")
        url = urllib.parse.urlsplit(self.base)
        if not url.hostname or url.username or url.query or url.fragment:
            raise ValueError()
        if url.scheme != "https" and not (url.scheme == "http" and url.hostname in ("127.0.0.1", "::1", "localhost")):
            raise ValueError()
        self.token = os.environ["TELEGRAM_BOT_TOKEN"]
        if not re.fullmatch(r"[0-9]+:[a-zA-Z0-9_-]+", self.token):
            raise ValueError()
        proxy = os.getenv("TELEGRAM_PROXY_URL")
        proxies = {"https": proxy, "http": proxy} if proxy else {}
        self.http = urllib.request.build_opener(NoRedirect(), urllib.request.ProxyHandler(proxies))

    def api(self, method, **params):
        url = self.base + "/bot" + self.token + "/" + method
        with self.http.open(url, urllib.parse.urlencode(params).encode(), timeout=20) as response:
            data = json.loads(response.read(65536))
        if not data["ok"]:
            raise ValueError()
        return data["result"]

    def download(self, item, output, limit):
        if item["size"] > limit:
            raise TooLarge()
        info = self.api("getFile", file_id=item["file_id"])
        if info.get("file_size", 0) > limit:
            raise TooLarge()
        path = info["file_path"]
        if "\\" in path or any(part in ("", ".", "..") for part in path.split("/")):
            raise ValueError()
        url = self.base + "/file/bot" + self.token + "/" + urllib.parse.quote(path, safe="/")
        with self.http.open(url, timeout=30) as response:
            if response.status != 200:
                raise ValueError()
            expected = int(response.headers.get("Content-Length", 0))
            if expected > limit:
                raise TooLarge()
            while chunk := response.read(65536):
                if output.tell() + len(chunk) > limit:
                    raise TooLarge()
                output.write(chunk)
            for size in (item["size"], info.get("file_size"), expected):
                if size and size != output.tell():
                    raise ValueError()
        return output.tell()


def directory(batch):
    if not re.fullmatch(r"[a-zA-Z0-9_-]{1,64}", batch):
        raise ValueError()
    flags = os.O_DIRECTORY | os.O_NOFOLLOW | os.O_RDONLY
    fd = os.open(os.environ["ORPHEUS_WORKSPACE_PATH"], flags)
    try:
        for name in (".orpheus", "telegram", batch):
            try:
                os.mkdir(name, 0o700, dir_fd=fd)
            except FileExistsError:
                pass
            child = os.open(name, flags, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except Exception:
        os.close(fd)
        raise


def publish(fd, name, write):
    tmp = secrets.token_hex(16)
    raw = os.open(tmp, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o600, dir_fd=fd)
    try:
        with os.fdopen(raw, "wb") as stream:
            count = write(stream)
        os.replace(tmp, name, src_dir_fd=fd, dst_dir_fd=fd)
        return count
    except Exception:
        os.unlink(tmp, dir_fd=fd)
        raise


def names(item):
    key = str(int(item["message_id"]))
    ext = os.path.splitext(item["name"])[1]
    if not re.fullmatch(r"\.[a-zA-Z0-9]{1,12}", ext) or ext.lower() == ".json":
        ext = ".bin"
    return key, key + ext


class Import:
    """Receive one signed length followed by that many bytes per file."""

    def download(self, item, output, limit):
        stream = sys.stdin.buffer
        length, = struct.unpack(">q", stream.read(8))
        if length == -1:
            raise TooLarge()
        if length == -2:
            raise FileNotFoundError()
        if length < 0 or length > limit or item["size"] and item["size"] != length:
            raise ValueError()
        left = length
        while left > 0:
            chunk = stream.read(min(left, 65536))
            if not chunk:
                raise EOFError()
            left -= output.write(chunk)
        return length


def main():
    request = json.loads(os.environ["ORPHEUS_TELEGRAM_REQUEST"])
    timeout = request["timeout_seconds"]
    deadline = time.monotonic() + timeout - min(3, timeout / 2)
    signal.signal(signal.SIGALRM, expire)
    importing = sys.argv[1:] == ["import"]
    if importing:
        api = Import()
    else:
        api = Telegram()
        if timed(deadline, lambda: api.api("getMe"))["id"] != request["bot_id"]:
            sys.exit("Telegram service identity mismatch")
    if not request["files"]:
        return
    batch = request["batch"]
    fd = directory(batch)
    remaining = request["limit"]
    try:
        # An operation retry has the same immutable manifest. Remove every
        # previous payload before granting the batch its byte allowance.
        for item in request["files"]:
            key, name = names(item)
            for entry in (key + ".json", name):
                try:
                    os.unlink(entry, dir_fd=fd)
                except FileNotFoundError:
                    pass
        for item in request["files"]:
            key, name = names(item)
            result = {"name": item["name"]}
            limit = min(remaining, item["limit"], 20 << 20)
            try:
                remaining -= publish(fd, name, lambda out: timed(deadline, lambda: api.download(item, out, limit)))
                result["path"] = f".orpheus/telegram/{batch}/{name}"
            except Expired:
                deadline = 0
                result["skipped"] = "batch deadline reached"
            except TooLarge:
                result["skipped"] = "file or batch size limit exceeded"
            except FileNotFoundError:
                result["skipped"] = "file unavailable"
            except Exception:
                if importing:
                    raise
                result["skipped"] = "file unavailable"
            publish(fd, key + ".json", lambda out: out.write(json.dumps(result).encode()))
    finally:
        os.close(fd)


try:
    main()
    if sys.argv[1:] == ["import"]:
        print("OK", flush=True)
except Exception:
    sys.exit("Telegram input preparation failed")
