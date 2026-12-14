# Idle setup windows and Linux I/O pressure

On force (Ubuntu kernel 6.17.0-41), Helix Ubuntu 2.12.56-linux-amd64 ran
Ghostty 1.3.1 with libxev's io_uring backend. The deployed launcher matched
the 2.12.56 tag (736e5c6bee) and the pre-change checkout byte for byte.

In eight seconds the host recorded 81.4% some and 78.4% full I/O pressure.
The desktop/display cgroup recorded 99.2% and 99.1% while its io.stat stayed
unchanged. nvme0n1 was 2.85% busy. BPF task snapshots at both ends showed
only the Helix Setup terminal's renderer and io threads with in_iowait set.
Both had psi_flags=1 and slept in io_uring_enter → io_cqring_wait. Each
ring's fdinfo showed three outstanding POLL_ADD operations (opcode 6).

[Linux 6.17 io_uring](https://github.com/torvalds/linux/blob/v6.17/io_uring/io_uring.c)
sets in_iowait while sleeping with pending requests unless the caller opts
out. Both calls used GETEVENTS alone. Waiting for terminal events can
therefore accrue PSI indefinitely without issuing block I/O.

## Reproduction and verification

Use a disposable container from the same image with no network, two CPUs,
1 GiB RAM, software GL and io_uring permitted as in the desktop. Run a
private D-Bus session and headless GNOME Shell with a virtual monitor as
retro. For each launcher, source just launch_terminal from the Ubuntu
start-zed-helix.sh and run the following in the same shell.

```bash
launch_terminal "Helix Setup" /tmp bash -c 'test -t 1 && test "$PWD" = /tmp && test "$1" = "two words" && echo ok >/tmp/pty-ok; sleep 10' _ "two words"
pid=$!
sleep 3
cat /tmp/pty-ok
cat /sys/fs/cgroup/io.{pressure,stat}
sleep 5
cat /sys/fs/cgroup/io.{pressure,stat}
wait "$pid"
```

Use a fresh marker for each run. Compare deltas of total (microseconds)
because rolling averages retain the previous terminal's history.

| GNOME Wayland, five seconds idle | some | full | Block counters |
| --- | ---: | ---: | --- |
| Ghostty 1.3.1 | 4,593,439 µs | 4,566,635 µs | unchanged |
| Kitty 0.41.1 | 0 µs | 0 µs | unchanged |

Kitty is already installed and used for Sway startup. Only the Ubuntu setup
and optional ACP log windows change. Manually launched Ghostty windows can
still trigger the same accounting. Recheck before switching back.

After an approved Ubuntu image build and rollout, start a fresh desktop,
verify the setup menu and ACP viewer, and repeat the idle cgroup measurement.
Existing sessions keep their running terminals. Check host PSI again after
those sessions drain naturally.
