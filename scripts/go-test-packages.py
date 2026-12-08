#!/usr/bin/env python3
"""Discover Git-owned Go packages without recursively walking generated trees.

Daily input includes tracked and nonignored untracked files. --commit selects an
exact Git tree; use --source-root for its extracted archive. Selection does not
check out that commit. Root main is opt-in because it embeds generated web/dist.
Run accepts Go test flags after -- and records its resolved package list on stderr.
"""

import argparse
import json
import os
from pathlib import Path, PurePosixPath
import subprocess
import sys


MODULES = dict(root="", relaykit="relaykit", tokenkit="token" + "kit")
DEPENDENCY_DIRS = {"node_modules", "_node_modules", "vendor"}
GENERATED_DIRS = {
    ".local-tests", ".playwright-mcp", ".omx", ".rsbuild", ".gocache",
    ".gomodcache", ".cache", "go-cache", "bun-cache",
}
GENERATED_ROOTS = {"logs", "$e"}
GENERATED_PREFIXES = (
    "web/dist/", "web/default/dist/", "web/classic/dist/",
    "artifacts/designs/", "artifacts/smoke-20261026/",
    "artifacts/ui-audit-20261112/",
)
# Keep artifacts and other tracked verification packages: only known outputs go here.
LIST_VALUE_FLAGS = {
    "asmflags", "buildmode", "buildvcs", "compiler", "gccgoflags", "gcflags",
    "installsuffix", "ldflags", "mod", "modfile", "overlay", "p", "pgo",
    "pkgdir", "tags", "toolexec",
}
LIST_BOOL_FLAGS = {"a", "asan", "cover", "msan", "race", "trimpath"}
TEST_VALUE_FLAGS = {
    "bench", "benchtime", "blockprofile", "blockprofilerate", "count", "covermode",
    "coverpkg", "coverprofile", "cpu", "cpuprofile", "fuzz", "fuzzminimizetime",
    "fuzztime", "list", "memprofile", "memprofilerate", "mutexprofile",
    "mutexprofilefraction", "o", "outputdir", "parallel", "run", "shuffle",
    "skip", "timeout", "trace", "vet",
}
COMMAND_LIMIT = 24000  # Below Windows' 32767 UTF-16 command-line limit.
BATCH_PACKAGES = 96


class CommandError(Exception):
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code


def checked_output(command, cwd, env=None):
    result = subprocess.run(command, cwd=cwd, env=env, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, check=False)
    if result.returncode:
        message = result.stderr.decode("utf-8", errors="replace").strip()
        raise CommandError(result.returncode, message or repr(command))
    return result.stdout


def git_files(repo, commit=None):
    if commit is None:
        args = ["ls-files", "-z", "--cached", "--others", "--exclude-standard"]
        revision = None
    else:
        revision = checked_output(
            ["git", "rev-parse", "--verify", commit + "^{commit}"], repo
        ).decode("ascii").strip()
        args = ["ls-tree", "-r", "-z", "--name-only", revision]
    data = checked_output(["git"] + args, repo)
    files = {os.fsdecode(name) for name in data.split(b"\0") if name}
    if commit is None:
        # The index still lists unstaged deletions, including removed module boundaries.
        files = {name for name in files
                 if not (name.endswith(".go") or PurePosixPath(name).name == "go.mod")
                 or (repo / name).is_file()}
    return sorted(files), revision


def excluded(path):
    parts = PurePosixPath(path).parts
    return (bool(set(parts[:-1]) & (DEPENDENCY_DIRS | GENERATED_DIRS | {"testdata"}))
            or any(part.startswith((".", "_")) for part in parts[:-1])
            or (parts[-1].endswith(".go") and parts[-1].startswith((".", "_")))
            or parts[0] in GENERATED_ROOTS
            or path.startswith(GENERATED_PREFIXES))


def discover(files, include_main=False):
    """Use the closest go.mod boundary, including otherwise unknown submodules."""
    boundaries = {""} | set(MODULES.values())
    boundaries.update(str(PurePosixPath(name).parent) for name in files
                      if PurePosixPath(name).name == "go.mod" and not excluded(name))
    boundaries.discard(".")
    directories = {name: set() for name in MODULES}
    skipped = set()
    names = {directory: name for name, directory in MODULES.items()}
    for filename in files:
        if not filename.endswith(".go") or excluded(filename):
            continue
        path = PurePosixPath(filename)
        if path.is_absolute() or ".." in path.parts:
            raise ValueError("unsafe Git path: " + repr(filename))
        directory = str(path.parent)
        directory = "" if directory == "." else directory
        parent = directory
        while parent not in boundaries:
            parent = parent.rpartition("/")[0]
        if parent not in names:
            skipped.add(parent)
            continue
        module = names[parent]
        if module == "root" and not directory and not include_main:
            continue
        relative = directory[len(parent):].lstrip("/")
        directories[module].add("./" + relative if relative else ".")
    return {name: sorted(paths) for name, paths in directories.items()}, sorted(skipped)


def list_flags(test_flags):
    """Forward build-selection flags, not test-binary flags, to go list."""
    result = []
    index = 0
    while index < len(test_flags):
        argument = test_flags[index]
        if argument == "-args":
            break
        flag, separator, unused_value = argument.lstrip("-").partition("=")
        if flag == "C":
            raise ValueError("go test -C is unsupported; use --source-root instead")
        if flag in LIST_VALUE_FLAGS:
            result.append(argument)
            if not separator:
                index += 1
                if index == len(test_flags):
                    raise ValueError("missing value for " + argument)
                result.append(test_flags[index])
        elif flag in LIST_BOOL_FLAGS:
            result.append(argument)
        elif flag in TEST_VALUE_FLAGS and not separator:
            index += 1
            if index == len(test_flags):
                raise ValueError("missing value for " + argument)
        index += 1
    return result


def command_size(command):
    # list2cmdline quotes spaces/backslashes exactly as subprocess does on Windows.
    return len(subprocess.list2cmdline(command).encode("utf-16-le")) // 2


def batches(prefix, packages, suffix=()):
    batch = []
    for package in packages:
        if (len(batch) >= BATCH_PACKAGES
                or command_size(prefix + batch + [package] + list(suffix)) >= COMMAND_LIMIT):
            if not batch:
                raise ValueError("command exceeds safe command-line length")
            yield batch
            batch = []
        if command_size(prefix + batch + [package] + list(suffix)) >= COMMAND_LIMIT:
            raise ValueError("command exceeds safe command-line length")
        batch.append(package)
    if batch:
        yield batch


def resolve_packages(go, cwd, directories, flags, env):
    packages = []
    prefix = [go, "list"] + flags + ["-e", "-json"]
    decoder = json.JSONDecoder()
    for batch in batches(prefix, directories):
        output = checked_output(prefix + batch, cwd, env).decode("utf-8")
        index = 0
        while index < len(output):
            if output[index].isspace():
                index += 1
                continue
            package, index = decoder.raw_decode(output, index)
            error = package.get("Error")
            dependency_errors = package.get("DepsErrors", [])
            # Match ./...: ignore only directories with no active source for these tags/GOOS.
            # Test-only packages remain valid, and real package/dependency errors stay fatal.
            if (error and not dependency_errors
                    and error.get("Err", "").startswith("build constraints exclude all Go files in ")
                    and not any(package.get(field) for field in
                                ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles", "InvalidGoFiles"))):
                continue
            errors = ([error] if error else []) + dependency_errors
            if errors:
                raise CommandError(1, "\n".join(item["Err"] for item in errors))
            packages.append(package["ImportPath"])
    return list(dict.fromkeys(packages))


def positive_int(value):
    number = int(value)
    if number <= 0:
        raise argparse.ArgumentTypeError("must be a positive integer")
    return number


def main(argv=None):
    argv = list(sys.argv[1:] if argv is None else argv)
    separator = argv.index("--") if "--" in argv else len(argv)
    test_flags = argv[separator + 1:] if separator < len(argv) else []
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("list", "run"))
    parser.add_argument("--module", choices=tuple(MODULES) + ("all",), default="root")
    parser.add_argument("--repo", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--source-root", type=Path,
                        help="source tree/archive to inspect and test (defaults to --repo)")
    parser.add_argument("--commit", help="select files from an exact commit, not the worktree")
    parser.add_argument("--include-main", action="store_true")
    parser.add_argument("--go", default="go", help="Go executable path (not a shell command)")
    parser.add_argument("--parallel", type=positive_int, help="go test -p package concurrency")
    parser.add_argument("--test-parallel", type=positive_int, help="go test -parallel limit")
    args = parser.parse_args(argv[:separator])
    try:
        repo = args.repo.resolve()
        root = (args.source_root or repo).resolve()
        files, revision = git_files(repo, args.commit)
        directories, skipped = discover(files, args.include_main)
        selected = list(MODULES) if args.module == "all" else [args.module]
        env = dict(os.environ, GOWORK="off")
        flags = list_flags(test_flags)
        if args.parallel and not any(flag == "-p" or flag.startswith("-p=") for flag in flags):
            flags = ["-p", str(args.parallel)] + flags
        plan = {"commit": revision, "source_root": str(root), "modules": {},
                "skipped_nested_modules": skipped}
        for module in selected:
            cwd = root / MODULES[module]
            if not (cwd / "go.mod").is_file():
                raise ValueError("missing module manifest: " + str(cwd / "go.mod"))
            paths = directories[module]
            plan["modules"][module] = {
                "directories": paths,
                "packages": resolve_packages(args.go, cwd, paths, flags, env),
            }
        serialized = json.dumps(plan, ensure_ascii=True, sort_keys=True)
        if args.action == "list":
            print(serialized)
            return 0
        print("go-test-packages: " + serialized, file=sys.stderr, flush=True)
        defaults = []
        if args.parallel:
            defaults += ["-p", str(args.parallel)]
        if args.test_parallel:
            defaults += ["-parallel", str(args.test_parallel)]
        split = test_flags.index("-args") if "-args" in test_flags else len(test_flags)
        before, after = test_flags[:split], test_flags[split:]
        prefix = [args.go, "test"] + defaults + before
        for module, package_list in plan["modules"].items():
            # Never invoke plain 'go test' for an empty list (which would test main).
            for batch in batches(prefix, package_list["packages"], after):
                result = subprocess.run(prefix + batch + after, cwd=root / MODULES[module],
                                        env=env, check=False)
                if result.returncode:
                    return result.returncode
        return 0
    except CommandError as error:
        print("go-test-packages: " + str(error), file=sys.stderr)
        return error.code
    except (OSError, ValueError, UnicodeError) as error:
        print("go-test-packages: " + str(error), file=sys.stderr)
        return 2


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
