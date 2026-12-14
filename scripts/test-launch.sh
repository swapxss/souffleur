#!/bin/sh
# Tests plugin/launch.sh against a stand-in for the souffleur binary: a script that records its
# arguments and stdin, prints to both streams and exits 3, as a broken build might.
#
# Usage: scripts/test-launch.sh   (exits non-zero when a check fails)
#        LAUNCH_SHELL=dash sh scripts/test-launch.sh   runs launch.sh under another shell than sh

set -u

here=$(cd "$(dirname "$0")" && pwd)
# Claude Code runs the hook command through /bin/sh; Ubuntu's is dash, macOS's another shell.
shell=${LAUNCH_SHELL:-sh}
launch=$here/../plugin/launch.sh
work=$(mktemp -d "${TMPDIR:-/tmp}/souffleur-launch.XXXXXX") || exit 1
trap 'rm -rf "$work"' EXIT

case $(uname -s) in
Darwin) os=darwin ;;
Linux) os=linux ;;
*) echo "skipped: launch.sh supports Darwin and Linux only" && exit 0 ;;
esac
case $(uname -m) in
arm64 | aarch64) arch=arm64 ;;
x86_64 | amd64) arch=amd64 ;;
*) echo "skipped: launch.sh supports arm64 and amd64 only" && exit 0 ;;
esac

checks=0
fails=0

# expect <description> <command...>
expect() {
	what=$1
	shift
	checks=$((checks + 1))
	if "$@"; then
		printf 'ok    %s\n' "$what"
	else
		printf 'FAIL  %s\n' "$what"
		fails=$((fails + 1))
	fi
}

same() { [ "$1" = "$2" ]; }
empty() { [ ! -s "$1" ]; }
absent() { [ ! -e "$1" ]; }
executable() { [ -n "$(find "$1" -prune -perm 755)" ]; }
# ls reads an inode number here, not a file name.
# shellcheck disable=SC2012
inode() { /bin/ls -di "$1" | awk '{ print $1 }'; }

# plugin <root> <build> <tag>: a plugin root with launch.sh and a stand-in for this platform.
# The stand-in is not executable in dist/, as after an unzip that dropped modes.
plugin() {
	mkdir -p "$1/dist"
	cp "$launch" "$1/launch.sh"
	printf '%s\n' "$2" >"$1/dist/BUILD"
	cat >"$1/dist/souffleur-$os-$arch" <<EOF
#!/bin/sh
# stand-in $3
printf '%s\n' "\$0" "\$@" >"\$RECORD.argv"
cat >"\$RECORD.stdin"
echo "stdout from the stand-in"
echo "stderr from the stand-in" >&2
exit 3
EOF
	chmod 644 "$1/dist/souffleur-$os-$arch"
}

# run <plugin root> [VAR=value ...]: runs launch.sh as Claude Code would, with a clean
# environment, the hook input on stdin and both streams captured.
input='{"session_id":"s-1","source":"startup","cwd":"/work"}'
run() {
	root=$1
	shift
	rm -f "$work/rec.argv" "$work/rec.stdin"
	if printf '%s' "$input" | env -i PATH="${TESTPATH:-$PATH}" RECORD="$work/rec" "$@" "$shell" "$root/launch.sh" >"$work/out" 2>"$work/err"; then
		status=0
	else
		status=$?
	fi
}

ran() { [ -f "$work/rec.argv" ]; }
# The path the stand-in ran as; empty when it did not run.
argv0() { sed -n 1p "$work/rec.argv" 2>/dev/null; }
quiet() { empty "$work/out" && empty "$work/err"; }
# idle <path>: launch.sh exited 0, printed nothing, ran nothing and left path uncreated.
idle() { same "$status" 0 && quiet && ! ran && absent "$1"; }

home="$work/a home"
mkdir -p "$home"
plugin "$work/p1" 1.0.0+aaaaaaa one

echo "# first run, binary under HOME"
run "$work/p1" HOME="$home"
bin="$home/.claude/souffleur/bin/1.0.0+aaaaaaa/souffleur"
expect "exits 0 although the binary exited 3" same "$status" 0
expect "prints nothing on stdout or stderr" quiet
expect "copies the binary under HOME" cmp -s "$work/p1/dist/souffleur-$os-$arch" "$bin"
expect "makes the copy executable" executable "$bin"
expect "runs the copy, not the plugin's file" same "$(argv0)" "$bin"
expect "passes exactly one argument, hook" same "$(sed -n '2,$p' "$work/rec.argv")" "hook"
expect "passes the hook input through on stdin" same "$(cat "$work/rec.stdin")" "$input"
expect "leaves no temporary file" same "$(find "$home/.claude/souffleur/bin/1.0.0+aaaaaaa" -name '.souffleur.*')" ""

echo "# second run, same build"
before=$(inode "$bin")
run "$work/p1" HOME="$home"
expect "does not copy an identical binary again" same "$(inode "$bin")" "$before"
expect "still runs it" ran

echo "# same build, different bytes"
plugin "$work/p1b" 1.0.0+aaaaaaa one-rebuilt
run "$work/p1b" HOME="$home"
expect "replaces a binary whose bytes differ" cmp -s "$work/p1b/dist/souffleur-$os-$arch" "$bin"

echo "# SOUFFLEUR_DIR and CLAUDE_PLUGIN_DATA"
run "$work/p1" HOME="$home" SOUFFLEUR_DIR="$work/conf"
expect "uses SOUFFLEUR_DIR/bin over HOME" cmp -s "$work/p1/dist/souffleur-$os-$arch" "$work/conf/bin/1.0.0+aaaaaaa/souffleur"
# The hook runs in the session's working directory, so a relative SOUFFLEUR_DIR would put
# builds into the person's project; it is ignored, as internal/config.Dir ignores it.
mkdir -p "$work/project"
rm -rf "$home/.claude"
(cd "$work/project" && run "$work/p1" HOME="$home" SOUFFLEUR_DIR="rel/conf")
expect "ignores a relative SOUFFLEUR_DIR: nothing lands in the working directory" same "$(find "$work/project" ! -path "$work/project")" ""
expect "and uses HOME instead" test -f "$home/.claude/souffleur/bin/1.0.0+aaaaaaa/souffleur"
# The tilde is literal here: it is the value as settings.json would pass it.
# shellcheck disable=SC2088
run "$work/p1" HOME="$home" SOUFFLEUR_DIR="~/tilde"
expect "expands a leading ~/ against HOME" test -f "$home/tilde/bin/1.0.0+aaaaaaa/souffleur"
run "$work/p1" HOME="$home" SOUFFLEUR_DIR= CLAUDE_PLUGIN_DATA="$work/data"
expect "uses CLAUDE_PLUGIN_DATA over both" cmp -s "$work/p1/dist/souffleur-$os-$arch" "$work/data/1.0.0+aaaaaaa/souffleur"
run "$work/p1" HOME="$home" SOUFFLEUR_DIR="$work/conf2" CLAUDE_PLUGIN_DATA=
expect "treats an empty CLAUDE_PLUGIN_DATA as unset" cmp -s "$work/p1/dist/souffleur-$os-$arch" "$work/conf2/bin/1.0.0+aaaaaaa/souffleur"

echo "# updates keep two builds"
plugin "$work/p2" 1.0.0+bbbbbbb two
plugin "$work/p3" 1.0.1+ccccccc three
mkdir -p "$work/data/notes"
run "$work/p2" CLAUDE_PLUGIN_DATA="$work/data"
expect "keeps the previous build after one update" test -f "$work/data/1.0.0+aaaaaaa/souffleur"
expect "installs the new build" test -f "$work/data/1.0.0+bbbbbbb/souffleur"
touch -t 202001010000 "$work/data/1.0.0+aaaaaaa"
touch -t 202101010000 "$work/data/1.0.0+bbbbbbb"
run "$work/p3" CLAUDE_PLUGIN_DATA="$work/data"
expect "removes the oldest build after a second update" absent "$work/data/1.0.0+aaaaaaa"
expect "keeps the newest other build" test -f "$work/data/1.0.0+bbbbbbb/souffleur"
expect "runs the current build" same "$(argv0)" "$work/data/1.0.1+ccccccc/souffleur"
expect "leaves directories that are not builds alone" test -d "$work/data/notes"
# A build directory newer than the running one, as after a downgrade.
mkdir -p "$work/data/9.9.9+fffffff"
touch -t 202301010000 "$work/data/9.9.9+fffffff"
touch -t 202201010000 "$work/data/1.0.0+bbbbbbb"
touch -t 202001010000 "$work/data/1.0.1+ccccccc"
run "$work/p3" CLAUDE_PLUGIN_DATA="$work/data"
expect "keeps the running build even when others are newer" test -f "$work/data/1.0.1+ccccccc/souffleur"
expect "then keeps only the newest other one" test -d "$work/data/9.9.9+fffffff"
expect "and removes the older one" absent "$work/data/1.0.0+bbbbbbb"

echo "# clock skew: other builds dated in the future"
# Two other builds touched while the clock ran ahead stay newest by mtime; the running build
# must still run and stay, with only the newest other one kept beside it.
mkdir -p "$work/skew/1.0.0+aaaaaaa" "$work/skew/1.0.0+bbbbbbb"
touch -t 203001010000 "$work/skew/1.0.0+aaaaaaa"
touch -t 203101010000 "$work/skew/1.0.0+bbbbbbb"
run "$work/p3" CLAUDE_PLUGIN_DATA="$work/skew"
expect "runs the current build although two others look newer" same "$(argv0)" "$work/skew/1.0.1+ccccccc/souffleur"
expect "keeps the current build's directory" test -f "$work/skew/1.0.1+ccccccc/souffleur"
expect "keeps the newest other build" test -d "$work/skew/1.0.0+bbbbbbb"
expect "removes the older other build" absent "$work/skew/1.0.0+aaaaaaa"

echo "# a prune from another session races this launch"
# Another session's prune removes this build's directory between the copy and the touch: a
# touch stand-in does that first. The directory must not come back as an empty file, and the
# next launch must copy and run the build again.
realtouch=$(command -v touch)
mkdir -p "$work/racebin"
cat >"$work/racebin/touch" <<EOF
#!/bin/sh
for a; do last=\$a; done
rm -rf "\$last"
exec "$realtouch" "\$@"
EOF
chmod 755 "$work/racebin/touch"
TESTPATH="$work/racebin:$PATH"
run "$work/p1" CLAUDE_PLUGIN_DATA="$work/race"
unset TESTPATH
lost() { same "$status" 0 && quiet; }
expect "exits 0 and prints nothing when it loses the race" lost
expect "leaves no file where the build directory belongs" absent "$work/race/1.0.0+aaaaaaa"
run "$work/p1" CLAUDE_PLUGIN_DATA="$work/race"
expect "the next launch runs the build again" same "$(argv0)" "$work/race/1.0.0+aaaaaaa/souffleur"
# A file that an earlier launch.sh, which did create one, left there is removed.
rm -rf "$work/race/1.0.0+aaaaaaa"
: >"$work/race/1.0.0+aaaaaaa"
run "$work/p1" CLAUDE_PLUGIN_DATA="$work/race"
expect "replaces a stray file where the build directory belongs, and runs the build" same "$(argv0)" "$work/race/1.0.0+aaaaaaa/souffleur"
rm -rf "$work/race/1.0.0+aaaaaaa"
ln -s "$work/nowhere" "$work/race/1.0.0+aaaaaaa"
run "$work/p1" CLAUDE_PLUGIN_DATA="$work/race"
expect "replaces a dangling link there too" same "$(argv0)" "$work/race/1.0.0+aaaaaaa/souffleur"

echo "# started from its own directory"
if (cd "$work/p1" && printf '%s' "$input" | env -i PATH="$PATH" RECORD="$work/rec" HOME="$home" "$shell" launch.sh >"$work/out" 2>"$work/err"); then status=0; else status=$?; fi
expect "finds dist/ next to it when \$0 has no directory" same "$(sed -n '2,$p' "$work/rec.argv")" "hook"

echo "# nothing to run"
mkdir -p "$work/fakebin"
cat >"$work/fakebin/uname" <<'EOF'
#!/bin/sh
case $1 in -s) echo "${FAKE_OS:-Linux}" ;; -m) echo "${FAKE_ARCH:-x86_64}" ;; esac
EOF
chmod 755 "$work/fakebin/uname"
TESTPATH="$work/fakebin:$PATH"
export TESTPATH
run "$work/p1" HOME="$work/h-os" FAKE_OS=FreeBSD
expect "unknown OS: exits 0, quiet, runs nothing, writes nothing" idle "$work/h-os/.claude"
run "$work/p1" HOME="$work/h-arch" FAKE_OS=Linux FAKE_ARCH=riscv64
expect "unknown architecture: exits 0, quiet, runs nothing, writes nothing" idle "$work/h-arch/.claude"
unset TESTPATH

plugin "$work/p4" 1.0.0+ddddddd four
rm "$work/p4/dist/souffleur-$os-$arch"
run "$work/p4" HOME="$work/h-nobin"
expect "no binary for this platform: exits 0, quiet, runs nothing, writes nothing" idle "$work/h-nobin/.claude"

plugin "$work/p5" 1.0.0+eeeeeee five
rm "$work/p5/dist/BUILD"
run "$work/p5" HOME="$work/h-nobuild"
expect "no BUILD file: exits 0, quiet, runs nothing, writes nothing" idle "$work/h-nobuild/.claude"

plugin "$work/p6" ../../escape six
run "$work/p6" HOME="$work/h-bad/x"
expect "a BUILD that is not one plain name: exits 0, quiet, runs nothing, writes nothing" idle "$work/h-bad"

run "$work/p1"
expect "no HOME, SOUFFLEUR_DIR or CLAUDE_PLUGIN_DATA: exits 0, quiet, runs nothing" idle "$work/nowhere"

printf 'blocks the data directory\n' >"$work/data-is-a-file"
run "$work/p1" CLAUDE_PLUGIN_DATA="$work/data-is-a-file"
expect "a data directory that cannot be created: exits 0, quiet, runs nothing" idle "$work/nowhere"

echo
echo "$((checks - fails)) of $checks checks passed"
[ "$fails" -eq 0 ]
