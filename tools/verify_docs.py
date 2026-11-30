"""Check repository documentation links and current runnable contracts."""
from collections import Counter
from pathlib import Path
import re
import shlex
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parents[1]
SKIP = {"bin", "build", "workspace", "node_modules", "__pycache__"}
LINK = re.compile(r"!?\[[^\]\n]*\]\(<?([^\s)>]+)>?(?: \"[^\"]*\")?\)")
FENCE = re.compile(r"^```[^\n]*\n.*?^```[^\n]*", re.M | re.S)


def read(path):
    return path.read_text(encoding="utf-8-sig")


def markdown(root):
    for path in sorted(root.rglob("*.md")):
        if not any(part.startswith(".") or part in SKIP for part in path.relative_to(root).parts):
            yield path


def anchors(source):
    used = Counter()
    found = set(re.findall(r'<a\s+(?:name|id)="([^"]+)"', source))
    for title in re.findall(r"^#{1,6}\s+(.+?)\s*#*\s*$", FENCE.sub("", source), re.M):
        slug = re.sub(r"[^\w\-\s]", "", title.lower()).replace(" ", "-")
        occurrence = used[slug]
        used[slug] += 1
        found.add(f"{slug}-{occurrence}" if occurrence else slug)
    return found


def yaml_paths(text):
    stack = []
    for line in text.splitlines():
        match = re.match(r"^( *)([a-z_][a-z0-9_]*):(?:\s+(.*))?$", line)
        if not match:
            continue
        depth, name, value = len(match[1]), match[2], match[3]
        while stack and stack[-1][0] >= depth:
            stack.pop()
        yield ".".join([parent for _, parent in stack] + [name])
        if value is None:
            stack.append((depth, name))


def verify():
    replacement = re.search(r"^replace[ \t]+github\.com/OpenYAS/yass[ \t]*=>[ \t]*(\./[^\s]+)", read(ROOT / "go.mod"), re.M)
    if replacement is None:
        raise SystemExit("go.mod must replace github.com/OpenYAS/yass with an in-tree path")
    yass = (ROOT / replacement[1]).resolve()
    if not yass.is_relative_to(ROOT) or not (yass / "go.mod").is_file():
        raise SystemExit(f"YASS module from go.mod is missing inside the source tree: {yass}")
    errors = []
    paths = list(markdown(ROOT))
    pages = {p.resolve(): read(p) for p in paths}
    local_links = 0
    for path, source in pages.items():
        body = FENCE.sub("", source)
        refs = re.findall(r"^\[[^\]\n]+\]:\s*<?([^\s>]+)", body, re.M)
        for href in [*LINK.findall(body), *refs]:
            if re.match(r"^(?:[\w+.-]+:|//)", href):
                continue
            target, _, fragment = unquote(href).partition("#")
            resolved = (path.parent / target).resolve() if target else path
            local_links += 1
            if not resolved.exists():
                errors.append(f"{path}: broken link {href}")
            elif resolved in pages and fragment and fragment not in anchors(pages[resolved]):
                errors.append(f"{path}: broken heading link {href}")

    client_cli = read(ROOT / "client/cmd/openquasar-client/main.go")
    server_cli = read(ROOT / "server/cmd/openquasar-server/main.go")
    admin_cli = read(ROOT / "server/cmd/openquasar-cli/main.go")
    makefile = read(ROOT / "Makefile")
    config = read(ROOT / "client/pkg/clientconf/config.go")
    flags = {
        program: set(re.findall(r'(?:fs|flag)\.\w+\("([\w-]+)"', source))
        for program, source in (
            ("openquasar-client", client_cli),
            ("openquasar-server", server_cli),
            ("openquasar-cli", admin_cli),
        )
    }
    admin_commands = set(re.findall(r'case "([\w.]+)":', admin_cli))
    wire_commands = set(re.findall(r'Cmd\w+\s*=\s*"([\w.]+)"', read(ROOT / "pkg/wire/wire.go")))
    targets = set(re.findall(r"^([\w-]+):", makefile, re.M))
    config_names = set(re.findall(r'yaml:"([\w]+)"', config))
    api = read(ROOT / "server/internal/api/api.go")
    sdk = read(ROOT / "sdk/ipc/gateway.go")
    yass_ipc = read(yass / "pkg/ipc/server.go")
    routes = set(re.findall(r'HandleFunc\("(?:\w+ )?(/[\w/{}.-]+)"', api + sdk + yass_ipc))
    types = read(yass / "pkg/device/device.go")
    models = set(re.findall(r'Model\w+\s*=\s*"([\w-]+)"', types))
    current = [
        "README.md", "docs/DEPLOYMENT.md", "docs/architecture/CURRENT_ARCHITECTURE.md",
        "docs/voice/CURRENT_VOICE_PIPELINE.md", "docs/hardware/README.md",
        "docs/hardware/STATION_LITE_1.md", "docs/sdk/API_REFERENCE.md",
        "docs/sdk/GETTING_STARTED.md", "docs/sdk/POLYGLOT_IPC_GUIDE.md", "docs/yass-integration.md",
    ]
    for name in current:
        source = pages[ROOT / name]
        for route in re.findall(r"(/api/v1/[\w/{}.-]+)", source):
            if route not in routes:
                errors.append(f"{name}: unknown route {route}")
        for block in re.findall(r"^```(?:bash|sh)\n(.*?)^```", source, re.M | re.S):
            for line in block.replace("\\\n", " ").splitlines():
                if not re.match(r"\s*(?:make\s|(?:\./)?(?:bin/)?openquasar-)", line):
                    continue
                args = shlex.split(line, comments=True)
                if not args:
                    continue
                program, *args = args
                bin_name = Path(program).name.removesuffix("-linux-arm64")
                if program == "make":
                    for arg in args:
                        if arg not in targets:
                            errors.append(f"{name}: unknown Make target {arg}")
                elif bin_name in flags:
                    for arg in args:
                        if arg.startswith("-") and arg.split("=")[0].lstrip("-") not in flags[bin_name]:
                            errors.append(f"{name}: unknown {bin_name} flag {arg}")
                    if bin_name == "openquasar-cli" and args and args[0] not in admin_commands:
                        errors.append(f"{name}: unknown admin command {args[0]}")
                    if bin_name == "openquasar-cli" and args[:1] == ["send"]:
                        if len(args) < 3 or args[2] not in wire_commands:
                            errors.append(f"{name}: invalid Wire command example {args}")
        for block in re.findall(r"^```yaml\n(.*?)^```", source, re.M | re.S):
            for key in yaml_paths(block):
                if any(part not in config_names for part in key.split(".")):
                    errors.append(f"{name}: unknown client YAML key {key}")

    for model in re.findall(r"^\| `([\w-]+)`", pages[ROOT / "docs/hardware/README.md"], re.M):
        if model not in models:
            errors.append(f"docs/hardware/README.md: unknown YASS model {model}")

    uniproxy_tests = read(ROOT / "compatibility/uniproxy/outbound_test.go")
    proto = read(ROOT / "compatibility/uniproxy/proto.go")
    transport = read(ROOT / "compatibility/uniproxy/client.go")
    voice = pages[ROOT / "docs/voice/CURRENT_VOICE_PIPELINE.md"]
    for pattern, source, context in (
        (r'voiceInputField\s*=\s*3|TestVoiceInput_ProtoField3NotTextInput', proto + uniproxy_tests, "VoiceInput protobuf field"),
        (r'TestVoiceInput_PCMNotMarkedOpus', uniproxy_tests, "PCM instead of Opus"),
        (r'VoiceInputStreamID\s+uint32\s*=\s*1', transport, "VoiceInput audio stream"),
        (r'BuildTextInputJSON[\s\S]{1,500}websocket\.TextMessage', transport, "JSON TextInput"),
        (r'TestVoiceInput_BinaryAAPIFrame', uniproxy_tests, "AAPI VoiceInput frame"),
    ):
        if not re.search(pattern, source):
            errors.append(f"missing source validation for {context}")
    for fmt in re.findall(r"`(audio/x-pcm;[^`]+)`", voice):
        if f'"{fmt}"' not in proto:
            errors.append(f"unknown UniProxy format {fmt}")
    for path in [ROOT / "docs/sdk/API_REFERENCE.md", yass / "docs/PLUGIN_API.md", yass / "docs/ru/PLUGIN_API.md"]:
        for route in re.findall(r"`(?:GET|POST) (/v1/[\w/.-]+)`", pages[path]):
            if route not in routes:
                errors.append(f"{path}: unknown route {route}")

    if errors:
        raise SystemExit("\n".join(errors))
    print(f"Checked {len(pages)} Markdown files, {local_links} local links and current documented contracts")


if __name__ == "__main__":
    verify()
