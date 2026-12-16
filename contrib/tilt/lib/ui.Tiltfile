# Copyright The Platform Mesh Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# UIs from a checkout of platform-mesh/ui (--ui-hot-reload, --ui-src).
#
# Without the flag a UI runs its released image (chart_service). With it:
#
#   ui-install       pnpm install in the checkout, again when the lockfile changes
#   build:<name>     `ng build --watch` on the host, ready once the first
#                    build has written index.html
#   <name>           the chart with an image of that build output; every
#                    rebuild is synced into the running pod (live_update),
#                    a browser reload shows it
#
# The portal backend is no watch build: its image is built in Docker from
# the checkout, a change of the backend or libs/portal-server-lib rebuilds it.
# Changes of libs/portal-ui-lib need a restart of build:portal.

load("./component.Tiltfile", "chart_service")
load("./helpers.py", "TILT_DIR")
load("./settings.Tiltfile", "UI_SRC")

_INSTALL = "ui-install"
_IMAGE_PREFIX = "ghcr.io/platform-mesh/"
# Changes trigger a full image rebuild and a fresh pod, not a sync.
_WORKSPACE_FILES = ["package.json", "pnpm-workspace.yaml", "pnpm-lock.yaml", "tsconfig.base.json", "tsconfig.angular.json", "tsconfig.node.json"]


def _src(path):
    return os.path.join(UI_SRC, path)


def _from_images(dockerfile):
    """Images of the FROM lines of a Dockerfile of the checkout, in order.

    The dev images run on the same base images as the released ones.
    """
    out = []
    for line in str(read_file(_src(dockerfile))).splitlines():
        parts = line.strip().split()
        if len(parts) >= 2 and parts[0].upper() == "FROM":
            out.append(parts[1])
    if not out:
        fail("{}: no FROM line".format(_src(dockerfile)))
    return out


def _dockerfile(name, contents):
    """Write a generated Dockerfile to .cache/ui/<name>.Dockerfile if changed; returns the path.

    Not dockerfile_contents: Tilt then takes <context>/Dockerfile as the
    Dockerfile and applies the checkout's <context>/Dockerfile.dockerignore,
    which is written for the workspace root and leaves out the build output.
    """
    path = os.path.join(TILT_DIR, ".cache/ui/{}.Dockerfile".format(name))
    local(
        "mkdir -p {d} && cat > {p}.tmp && (cmp -s {p}.tmp {p} && rm {p}.tmp || mv {p}.tmp {p})".format(d=os.path.dirname(path), p=path),
        stdin=contents,
        quiet=True,
        echo_off=True,
    )
    return path


def _install(ctx, label):
    """The one pnpm install all watch builds wait for."""
    if ctx.cache.get(_INSTALL):
        return
    ctx.cache[_INSTALL] = True
    local_resource(
        _INSTALL,
        cmd="pnpm install --frozen-lockfile",
        dir=UI_SRC,
        deps=[_src("pnpm-lock.yaml")],
        labels=[label],
        allow_parallel=True,
    )


def _watch(c, ctx, app, cmd, outputs):
    """build:<name>: cmd in apps/<app> on the host, ready when every output has an index.html."""
    _install(ctx, c.label)
    check = " && ".join(["test -f {}/index.html".format(_src(o)) for o in outputs])
    local_resource(
        "build:" + c.name,
        serve_cmd=cmd,
        serve_dir=_src(os.path.join("apps", app)),
        resource_deps=[_INSTALL],
        readiness_probe=probe(period_secs=5, exec=exec_action(["sh", "-c", check])),
        labels=[c.label],
        allow_parallel=True,
    )
    return "build:" + c.name


def _ng_watch(project=None):
    # Keep the output directory: Tilt watches it as the image's build context.
    return " ".join(["pnpm exec ng build"] + ([project] if project else []) + ["--watch --configuration development --delete-output-path=false"])


def _nginx_ui(c, ctx, app, dirs):
    """An nginx UI of the checkout: dirs maps output directories under apps/<app> to their path in the web root."""
    image = _IMAGE_PREFIX + c.name
    runtime = _from_images("apps/{}/Dockerfile".format(app))[-1]
    context = _src(os.path.join("apps", app))
    lines = ["FROM " + runtime, "COPY nginx.conf /etc/nginx/nginx.conf"]
    syncs = []
    for out, dest in dirs.items():
        local("mkdir -p " + os.path.join(context, out), quiet=True, echo_off=True)
        lines.append("COPY {} /usr/share/nginx/html/{}".format(out, dest))
        syncs.append(sync(os.path.join(context, out), "/usr/share/nginx/html/" + dest))
    # The chart runs nginx as uid 101; live_update writes as that user.
    lines.append("RUN chmod -R a+rwX /usr/share/nginx/html")
    docker_build(
        image,
        context,
        dockerfile=_dockerfile(c.name, "\n".join(lines) + "\n"),
        only=["nginx.conf"] + list(dirs.keys()),
        live_update=[fall_back_on([os.path.join(context, "nginx.conf")])] + syncs,
    )
    return image


def _iam_ui(c, ctx):
    # The ui and wc projects compile the lib project from source (tsconfig paths).
    watch = _watch(
        c,
        ctx,
        "iam-ui",
        "pnpm exec concurrently --kill-others --names ui,wc '{} --deploy-url=/ui/iam/ui/' '{} --deploy-url=/ui/iam/wc/'".format(
            _ng_watch("ui"), _ng_watch("wc")
        ),
        ["apps/iam-ui/dist-ui", "apps/iam-ui/dist-wc"],
    )
    image = _nginx_ui(c, ctx, "iam-ui", {"dist-ui": "ui/iam/ui", "dist-wc": "ui/iam/wc"})
    return chart_service(live_image=image, resource_deps=[watch])(c, ctx)


def _marketplace_ui(c, ctx):
    watch = _watch(c, ctx, "marketplace-ui", _ng_watch(), ["apps/marketplace-ui/dist"])
    image = _nginx_ui(c, ctx, "marketplace-ui", {"dist": "ui/marketplace/ui"})
    return chart_service(live_image=image, resource_deps=[watch])(c, ctx)


_PORTAL_BROWSER = "apps/portal/frontend/dist/frontend/browser"


def _portal_ui(c, ctx, overrides):
    # The frontend uses the built libs/portal-ui-lib: build it once first.
    watch = _watch(
        c,
        ctx,
        "portal/frontend",
        "pnpm --filter '@platform-mesh/portal-frontend^...' run build && pnpm run extract-versions && " + _ng_watch(),
        [_PORTAL_BROWSER],
    )
    local("mkdir -p " + _src(_PORTAL_BROWSER), quiet=True, echo_off=True)
    froms = _from_images("apps/portal/Dockerfile")
    image = _IMAGE_PREFIX + "portal"
    # apps/portal/Dockerfile, with the frontend from the host build instead of
    # built in Docker; a frontend change thus never rebuilds the image.
    dockerfile = """FROM {build} AS build
WORKDIR /workspace
COPY package.json ./
RUN npm install --global "$(node --print "require('./package.json').packageManager")"
COPY . ./
RUN pnpm install --frozen-lockfile --filter "@platform-mesh/portal-backend..."
RUN pnpm --filter "@platform-mesh/portal-backend..." run build
RUN pnpm --filter @platform-mesh/portal-backend deploy --prod /app/backend

FROM {runtime}
COPY --from=build --chown=1001:1001 /app/backend /app/backend
COPY --chown=1001:1001 {browser} /app/frontend/dist/frontend/browser
# live_update writes as the chart's user.
RUN chmod -R a+rwX /app/frontend
WORKDIR /app/backend
EXPOSE 3000
USER 1001:1001
CMD ["node", "dist/main"]
""".format(build=froms[0], runtime=froms[-1], browser=_PORTAL_BROWSER)
    # The frontend's package.json: pnpm refuses a workspace project directory without one.
    backend = ["apps/portal/backend", "libs/portal-server-lib", "apps/portal/frontend/package.json"]
    docker_build(
        image,
        UI_SRC,
        dockerfile=_dockerfile(c.name, dockerfile),
        only=_WORKSPACE_FILES + backend + [_PORTAL_BROWSER],
        ignore=["**/node_modules", "**/coverage", "apps/portal/backend/dist", "libs/portal-server-lib/dist"],
        live_update=[
            fall_back_on([_src(p) for p in _WORKSPACE_FILES + backend]),
            sync(_src(_PORTAL_BROWSER), "/app/frontend/dist/frontend/browser"),
        ],
    )
    return chart_service(overrides=overrides, live_image=image, resource_deps=[watch])(c, ctx)


def ui_service(name, overrides={}):
    """Runtime of a UI component: the released image, or the checkout's build with --ui-hot-reload.

    name:      portal, iam-ui or marketplace-ui
    overrides: Tilt-only chart values, as for chart_service
    """
    if not UI_SRC:
        return chart_service(overrides=overrides)
    if name == "portal":
        return lambda c, ctx: _portal_ui(c, ctx, overrides)
    if overrides:
        fail("ui_service({}): overrides are only implemented for the portal".format(name))
    if name == "iam-ui":
        return _iam_ui
    if name == "marketplace-ui":
        return _marketplace_ui
    fail("ui_service: unknown UI {}".format(name))
