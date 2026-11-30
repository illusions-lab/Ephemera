"""Exercise the interactive dual-pool setup through a real terminal."""

import os
import re
import subprocess
import sys
import time

import pexpect
import pyte


class Terminal:
    def __init__(self, ephe, root):
        self.child = pexpect.spawn(
            ephe, ["setup", "--local-dir", root + "/configured"],
            dimensions=(52, 120), env={**os.environ, "TERM": "xterm-256color", "LC_ALL": "C.UTF-8"},
        )
        self.screen = pyte.Screen(120, 52)
        self.stream = pyte.ByteStream(self.screen)
        self.transcript = bytearray()

    def until(self, reason, predicate, timeout=30):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            try:
                chunk = self.child.read_nonblocking(size=4096, timeout=0.2)
            except pexpect.TIMEOUT:
                chunk = b""
            except pexpect.EOF as error:
                raise AssertionError(f"setup exited before {reason}\n{self.display()}") from error
            self.stream.feed(chunk)
            self.transcript.extend(chunk)
            result = predicate()
            if result:
                return result
        raise TimeoutError(f"setup timed out waiting for {reason}\n{self.display()}")

    def display(self):
        return "\n".join(row.rstrip() for row in self.screen.display).strip()

    def view(self, text):
        self.until(text, lambda: text in self.display())

    def focused(self, label):
        return next(
            (row for row in self.screen.display if label in row and row.lstrip().startswith(("┃", "?"))),
            "",
        )

    def focus(self, label):
        self.until(f"focused {label}", lambda: self.focused(label))

    def selected_row(self, option):
        return next(
            (row for row in self.screen.display if row.lstrip(" ┃?").startswith(">") and option in row),
            "",
        )

    def select(self, option, through=()):
        for next_option in through:
            self.child.send(b"\033[B")
            self.until(next_option, lambda: self.selected_row(next_option))
        self.until(option, lambda: self.selected_row(option))
        self.child.send(b"\r")

    def field_value(self, title):
        rows = self.screen.display
        row = self.focused(title)
        if not row:
            return None
        for line in rows[rows.index(row) + 1:][:3]:
            marker, _, value = line.lstrip(" ┃?").partition(" ")
            if marker == ">":
                return value.strip()
        return None

    def field(self, title, following, value=None):
        self.focus(title)
        if value is not None:
            self.child.send(b"\x15" + value.encode())
            self.until(f"{title} value", lambda: self.field_value(title) == value)
        # A newly displayed Huh form may still be initializing terminal modes.
        # Retry only if the field we intended to advance is still active.
        for _ in range(3):
            if self.focused(title):
                self.child.send(b"\t")
            try:
                self.until(f"focused {following}", lambda: self.focused(following), timeout=1.5)
                return
            except TimeoutError:
                if not self.focused(title):
                    break
        self.focus(following)


def edit_pool(terminal, release, cpus=None, concurrency=None):
    terminal.view(f"Ubuntu {release} LTS · Job intake")
    terminal.select("Run jobs")
    cpu = "CPU cores per job VM"
    memory = "Memory per job VM (MiB)"
    disk = "Disk per job VM (GiB)"
    limit = "Maximum concurrent jobs for this image"
    terminal.field(cpu, memory, cpus)
    terminal.field(memory, disk)
    terminal.field(disk, limit)
    terminal.field(limit, "Open advanced pool settings?", concurrency)
    terminal.focus("Open advanced pool settings?")
    terminal.child.send(b"\r")


def run(ephe, root):
    terminal = Terminal(ephe, root)
    try:
        terminal.view("How will you use this server?")
        terminal.select("Execute jobs")
        terminal.view("Which operating systems should this host support?")
        terminal.child.send(b"\033[B")
        selected = terminal.until("Ubuntu 24.04 LTS selection", lambda: terminal.selected_row("Ubuntu 24.04 LTS"))
        terminal.child.send(b" ")
        terminal.until("Ubuntu 24.04 LTS checkbox change", lambda: terminal.selected_row("Ubuntu 24.04 LTS") not in ("", selected))
        terminal.child.send(b"\r")

        edit_pool(terminal, "24.04")
        edit_pool(terminal, "26.04", concurrency="2")
        terminal.view("Review local runner settings")
        terminal.select(
            "Edit Ubuntu 24.04 LTS",
            through=("Edit job intake", "Change selected images", "Edit Ubuntu 24.04 LTS"),
        )
        edit_pool(terminal, "24.04", cpus="3")
        terminal.view("Review local runner settings")
        terminal.select("Continue to GitHub")
        terminal.focus("GitHub Runner Group")
        terminal.child.send(b"\r")
        match = terminal.until(
            "browser URL", lambda: re.search(rb"http://127\.0\.0\.1:\d+/setup/[0-9a-f]{64}", terminal.transcript),
        )
        subprocess.run([sys.executable, "scripts/ci-setup-browser.py", match[0].decode(), root], check=True)
        terminal.view("Review configuration")
        terminal.select("Save configuration")
        terminal.child.expect(pexpect.EOF, timeout=30)
        terminal.child.close()
        if terminal.child.exitstatus != 0:
            raise AssertionError(f"setup exited with {terminal.child.exitstatus}")
    finally:
        if terminal.child.isalive():
            terminal.child.close(force=True)
        sys.stdout.buffer.write(terminal.transcript)


if __name__ == "__main__":
    run(*sys.argv[1:])
