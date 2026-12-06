// The landing page's flow diagram (docs/overrides/home.html).
//
// It draws, as inline SVG, the shape of docs/guides/assets/overview.png: your
// product calls dac-plane through the Surface API, an identity provider issues
// the tokens, and agent runtimes, environments, connectors, enforcement and
// artifact stores connect to dac-plane through adapters. Each group shows the
// tools that can fill it, with one active.
//
// A loop then walks one task through it: each step sends a dot along one
// connector and lights the records dac-plane writes. At the end of a loop every
// group moves to another tool while the records stay lit.
//
// The Pause button holds the loop where it is, dot and caption included. With
// reduced motion requested, the diagram is drawn once with every record lit,
// nothing moves, and the button is hidden.
(function () {
  "use strict";

  var figure = document.querySelector(".dp-flow");
  if (!figure) {
    return;
  }
  var canvas = figure.querySelector(".dp-flow__canvas");
  var caption = figure.querySelector(".dp-flow__caption");
  var toggle = figure.querySelector(".dp-flow__toggle");
  var logoBase = figure.getAttribute("data-logos");
  var iconSprite = figure.getAttribute("data-icons");
  var NS = "http://www.w3.org/2000/svg";
  var narrow = window.matchMedia("(max-width: 44.9375em)");
  var still = window.matchMedia("(prefers-reduced-motion: reduce)");

  // The groups. Each item is [name, logo file in assets/logos/, how a caption
  // names it when that differs from the name].
  var groups = {
    surface: { label: "your product", items: [
      ["Web app", "web.svg", "web app"],
      ["Slack", "slack.svg", "Slack app"],
      ["IDE", "ide.svg", "IDE extension"],
      ["Chat", "chat.svg", "chat app"],
      ["Tickets", "tickets.svg", "ticket system"],
      ["Discord", "discord.svg", "Discord bot"],
      ["API", "api.svg", "API client"]
    ] },
    identity: { label: "identity provider", items: [
      ["Keycloak", "keycloak.png"], ["Okta", "okta.svg"], ["Auth0", "auth0.svg"]
    ] },
    runtime: { label: "agent runtimes", items: [
      ["Codex", "codex.svg"], ["Claude Code", "claude-code.svg"], ["OpenCode", "opencode.svg"],
      ["Cursor", "cursor.png"], ["Factory Droid", "factory-droid.png"], ["GitHub Copilot", "githubcopilot.svg"],
      ["Gemini CLI", "googlegemini.svg"], ["Windsurf", "windsurf.svg"], ["Amp", "amp.svg"]
    ] },
    environment: { label: "environments", items: [
      ["E2B", "e2b.jpg"], ["Kubernetes", "kubernetes.svg"], ["Daytona", "daytona.png"],
      ["Coder", "coder.png"], ["Docker", "docker.svg"], ["Modal", "modal.svg"],
      ["Fly.io", "flydotio.svg"], ["Podman", "podman.svg"], ["VMs", "vms.svg", "a VM"]
    ] },
    connector: { label: "connectors", items: [
      ["GitHub", "github.svg"], ["GitLab", "gitlab.svg"], ["Jira", "jira.svg"],
      ["Linear", "linear.svg"], ["Notion", "notion.svg"], ["Confluence", "confluence.svg"],
      ["Google Drive", "googledrive.svg"], ["Zendesk", "zendesk.svg"], ["Asana", "asana.svg"]
    ] },
    enforcement: { label: "enforcement", items: [
      ["Policy engine", "policy.svg", "a policy engine"], ["Tool gateway", "tool-gateway.svg", "a tool gateway"],
      ["Vault", "vault.svg"], ["Envoy", "envoyproxy.svg"], ["Secrets", "secrets.svg", "a secrets broker"]
    ] },
    store: { label: "artifact stores", items: [
      ["S3", "s3.svg"], ["SeaweedFS", "seaweedfs.svg"], ["MinIO", "minio.svg"],
      ["Cloud Storage", "googlecloudstorage.svg", "Google Cloud Storage"], ["R2", "cloudflare.svg", "Cloudflare R2"]
    ] }
  };
  var providers = ["runtime", "environment", "connector", "enforcement", "store"];

  // The records dac-plane owns; each name is also its icon in records.svg.
  var records = ["task", "attempt", "question", "decision", "budget", "artifact", "audit", "result", "review"];

  // One loop. A move is [connector, direction, kind]: "in" travels towards
  // dac-plane, "out" away from it; kind "ask" marks a question for a person.
  var steps = [
    { say: "Someone signed in with {identity} asks for work in your {surface}.", moves: [["identity", "in"], ["surface", "in"]], lit: ["task", "audit"] },
    { say: "dac-plane starts an attempt on {runtime} in {environment}.", moves: [["runtime", "out"], ["environment", "out"]], lit: ["attempt", "budget"] },
    { say: "The agent wants to comment on {connector}, so it asks first.", moves: [["runtime", "in", "ask"]], lit: ["question"] },
    { say: "The question reaches a person in your {surface}.", moves: [["surface", "out", "ask"]], lit: [] },
    { say: "They approve it once, and the decision is kept.", moves: [["surface", "in"]], lit: ["decision"] },
    { say: "The call passes {enforcement}, and the {connector} connector makes it.", moves: [["enforcement", "out"], ["connector", "out"]], lit: [] },
    { say: "The output is stored in {store} and proposed as a result.", moves: [["store", "in"]], lit: ["artifact", "result"] },
    { say: "Your user reviews the result in your {surface}.", moves: [["surface", "out"]], lit: ["review"] },
    { say: "Swap any of them. The record stays.", swap: true, lit: [] }
  ];

  // Wide, in three columns: who asks on the left (your product and the
  // identity provider), dac-plane in the middle, and the providers that do the
  // work on the right, all centred on dac-plane. Narrow: the product and the
  // identity provider above dac-plane, the providers stacked on a spine below.
  // Lines from the product and the identity provider are drawn towards
  // dac-plane; provider lines are drawn from dac-plane outward.
  var layouts = {
    wide: function () {
      var plane = { x: 400, y: 120, w: 320, h: 350 };
      var middle = plane.y + plane.h / 2;
      var boxes = {
        surface: { x: 20, y: middle - 134, w: 280, h: 148, cols: 4, tile: 40, gap: 14 },
        identity: { x: 20, y: middle + 54, w: 280, h: 80, cols: 9, tile: 32, gap: 10 }
      };
      var lines = {
        surface: { points: [[300, middle - 60], [400, middle - 60]], inward: true },
        identity: { points: [[300, middle + 94], [400, middle + 94]], inward: true }
      };
      var height = 74;
      var gap = 8;
      var top = middle - (5 * height + 4 * gap) / 2;
      providers.forEach(function (key, i) {
        var y = top + i * (height + gap);
        boxes[key] = { x: 820, y: y, w: 350, h: height, cols: 9, tile: 29, gap: 7 };
        lines[key] = { curve: [[720, plane.y + 50 + i * 62.5], [820, y + height / 2]] };
      });
      return {
        top: top - 4, width: 1190, height: 500 - top + 4, boxes: boxes, lines: lines, plane: plane,
        chips: { cols: 3, w: 90, h: 66, gap: 12, top: 76, icon: 22 },
        sizes: { role: 11, name: 13, title: 19, sub: 12, chip: 11.5, edge: 11, packet: 5.5 },
        labels: [["Surface API", 350, middle - 72, "middle"], ["tokens", 350, middle + 82, "middle"], ["adapters", 770, plane.y - 2, "middle"]],
        footer: true
      };
    },
    narrow: function () {
      var plane = { x: 10, y: 184, w: 340, h: 262 };
      var boxes = {
        surface: { x: 10, y: 0, w: 340, h: 76, cols: 9, tile: 28, gap: 7 },
        identity: { x: 120, y: 92, w: 230, h: 66, cols: 9, tile: 24, gap: 6 }
      };
      var lines = {
        surface: { points: [[60, 76], [60, plane.y]], inward: true },
        identity: { points: [[235, 158], [235, plane.y]], inward: true }
      };
      var bottom = plane.y + plane.h;
      providers.forEach(function (key, i) {
        var y = bottom + 32 + i * 84;
        boxes[key] = { x: 36, y: y, w: 314, h: 72, cols: 9, tile: 24, gap: 6 };
        lines[key] = { points: [[20, bottom], [20, y + 36], [36, y + 36]] };
      });
      return {
        top: 0, width: 360, height: bottom + 32 + 5 * 84, boxes: boxes, lines: lines, plane: plane,
        chips: { cols: 3, w: 100, h: 58, gap: 8, top: 62, icon: 18 },
        sizes: { role: 9.5, name: 10.5, title: 15, sub: 10, chip: 10, edge: 9, packet: 4.5 },
        labels: [["Surface API", 68, 120, "start"]],
        footer: false
      };
    }
  };

  function make(name, attrs, parent, text) {
    var node = document.createElementNS(NS, name);
    Object.keys(attrs).forEach(function (key) {
      node.setAttribute(key, attrs[key]);
    });
    if (text !== undefined) {
      node.textContent = text;
    }
    parent.appendChild(node);
    return node;
  }

  var view; // what the current drawing holds, rebuilt on every draw()
  var run = 0; // bumped to stop a running loop
  var paused = false;

  function draw() {
    var layout = narrow.matches ? layouts.narrow() : layouts.wide();
    var size = layout.sizes;
    canvas.textContent = "";
    var svg = make("svg", {
      viewBox: "0 " + layout.top + " " + layout.width + " " + layout.height,
      class: "dp-flow__svg",
      "aria-hidden": "true",
      focusable: "false"
    }, canvas);
    view = { svg: svg, size: size, lines: {}, groups: {}, chips: {}, pick: {} };

    // Connectors first, so boxes sit on top of their ends.
    Object.keys(layout.lines).forEach(function (key) {
      var spec = layout.lines[key];
      var d;
      if (spec.curve) {
        var a = spec.curve[0];
        var b = spec.curve[1];
        var mid = (a[0] + b[0]) / 2;
        d = "M" + a + " C" + mid + "," + a[1] + " " + mid + "," + b[1] + " " + b;
      } else {
        d = "M" + spec.points.map(String).join(" L");
      }
      var path = make("path", { d: d, class: "dp-flow__line" }, svg);
      view.lines[key] = { path: path, inward: Boolean(spec.inward) };
    });
    layout.labels.forEach(function (l) {
      make("text", { x: l[1], y: l[2], "text-anchor": l[3], class: "dp-flow__edge", "font-size": size.edge }, svg, l[0]);
    });

    // dac-plane and the records it owns.
    var p = layout.plane;
    make("rect", { x: p.x, y: p.y, width: p.w, height: p.h, rx: 12, class: "dp-flow__plane" }, svg);
    make("text", { x: p.x + 20, y: p.y + 32, class: "dp-flow__title", "font-size": size.title }, svg, "dac-plane");
    make("text", { x: p.x + 20, y: p.y + 32 + size.sub + 8, class: "dp-flow__sub", "font-size": size.sub }, svg, "owns the record");
    var c = layout.chips;
    var left = p.x + (p.w - (c.cols * c.w + (c.cols - 1) * c.gap)) / 2;
    records.forEach(function (record, i) {
      var x = left + (i % c.cols) * (c.w + c.gap);
      var y = p.y + c.top + Math.floor(i / c.cols) * (c.h + c.gap);
      var g = make("g", { class: "dp-flow__chip" }, svg);
      make("rect", { x: x, y: y, width: c.w, height: c.h, rx: 8 }, g);
      make("use", { href: iconSprite + "#" + record, x: x + (c.w - c.icon) / 2, y: y + c.h * 0.2, width: c.icon, height: c.icon }, g);
      make("text", { x: x + c.w / 2, y: y + c.h * 0.82, "text-anchor": "middle", "font-size": size.chip }, g, record);
      view.chips[record] = g;
    });
    if (layout.footer) {
      make("text", { x: p.x + p.w / 2, y: p.y + p.h - 16, "text-anchor": "middle", class: "dp-flow__sub", "font-size": size.sub }, svg, "providers never write the record");
    }

    // The groups of tools: a label, the active tool's name, and its tiles.
    Object.keys(layout.boxes).forEach(function (key) {
      var b = layout.boxes[key];
      var group = groups[key];
      make("rect", { x: b.x, y: b.y, width: b.w, height: b.h, rx: 10, class: "dp-flow__node" }, svg);
      make("text", { x: b.x + 14, y: b.y + 20, class: "dp-flow__role", "font-size": size.role }, svg, group.label);
      var name = make("text", { x: b.x + b.w - 14, y: b.y + 20, "text-anchor": "end", class: "dp-flow__name", "font-size": size.name }, svg, group.items[0][0]);
      var tiles = group.items.map(function (item, i) {
        var x = b.x + 14 + (i % b.cols) * (b.tile + b.gap);
        var y = b.y + 32 + Math.floor(i / b.cols) * (b.tile + b.gap);
        var g = make("g", { class: "dp-flow__tool" + (i === 0 ? " is-active" : "") }, svg);
        make("rect", { x: x, y: y, width: b.tile, height: b.tile, rx: b.tile * 0.24, class: "dp-flow__tile" }, g);
        make("image", { x: x + b.tile * 0.18, y: y + b.tile * 0.18, width: b.tile * 0.64, height: b.tile * 0.64, href: logoBase + item[1] }, g);
        return g;
      });
      view.groups[key] = { name: name, tiles: tiles };
      view.pick[key] = 0;
    });
  }

  function words(text) {
    return text.replace(/\{(\w+)\}/g, function (_, key) {
      var item = groups[key].items[view.pick[key]];
      return item[2] || item[0];
    });
  }

  function light(names, on) {
    names.forEach(function (name) {
      view.chips[name].classList.toggle("is-lit", on);
      if (name === "question") {
        view.chips[name].classList.toggle("is-ask", on);
      }
    });
  }

  // Calls step(elapsed) on every frame with the time spent unpaused, until it
  // returns true. Rejects once the loop has been stopped.
  function clock(token, step) {
    return new Promise(function (resolve, reject) {
      var elapsed = 0;
      var last = null;
      function frame(now) {
        if (token !== run) {
          reject(new Error("stopped"));
          return;
        }
        if (last !== null && !paused) {
          elapsed += now - last;
        }
        last = now;
        if (step(elapsed)) {
          resolve();
        } else {
          requestAnimationFrame(frame);
        }
      }
      requestAnimationFrame(frame);
    });
  }

  function wait(ms, token) {
    return clock(token, function (elapsed) { return elapsed >= ms; });
  }

  // Moves a dot along one connector, towards dac-plane for "in".
  function travel(move, token) {
    var line = view.lines[move[0]];
    var length = line.path.getTotalLength();
    var forward = line.inward === (move[1] === "in");
    var dot = make("circle", { r: view.size.packet, class: "dp-flow__packet" + (move[2] === "ask" ? " is-ask" : "") }, view.svg);
    line.path.classList.add("is-busy");
    var duration = 600;
    return clock(token, function (elapsed) {
      var t = Math.min(elapsed / duration, 1);
      var eased = t < 0.5 ? 2 * t * t : 1 - Math.pow(-2 * t + 2, 2) / 2;
      var at = line.path.getPointAtLength(length * (forward ? eased : 1 - eased));
      dot.setAttribute("cx", at.x);
      dot.setAttribute("cy", at.y);
      return t >= 1;
    }).then(function () {
      dot.remove();
      line.path.classList.remove("is-busy");
    }, function (stopped) {
      dot.remove();
      throw stopped;
    });
  }

  function swap(token) {
    var keys = Object.keys(view.groups);
    keys.forEach(function (key) { view.groups[key].name.classList.add("is-swapping"); });
    return wait(200, token).then(function () {
      keys.forEach(function (key) {
        var g = view.groups[key];
        g.tiles[view.pick[key]].classList.remove("is-active");
        view.pick[key] = (view.pick[key] + 1) % groups[key].items.length;
        g.tiles[view.pick[key]].classList.add("is-active");
        g.name.textContent = groups[key].items[view.pick[key]][0];
        g.name.classList.remove("is-swapping");
      });
    });
  }

  function loop(token) {
    light(records, false);
    var chain = wait(200, token);
    steps.forEach(function (step) {
      chain = chain.then(function () {
        caption.textContent = words(step.say);
        if (step.swap) {
          return wait(250, token).then(function () { return swap(token); });
        }
        return Promise.all(step.moves.map(function (move) { return travel(move, token); }))
          .then(function () { light(step.lit, true); });
      }).then(function () {
        return wait(step.swap ? 1500 : 750, token);
      });
    });
    chain.then(function () { loop(token); }, function () { /* stopped */ });
  }

  function setPaused(value) {
    paused = value;
    figure.classList.toggle("is-paused", paused);
    toggle.setAttribute("aria-pressed", String(paused));
    toggle.textContent = paused ? "Play" : "Pause";
  }

  toggle.addEventListener("click", function () { setPaused(!paused); });

  function start() {
    run += 1;
    draw();
    toggle.hidden = still.matches;
    if (still.matches) {
      light(records, true);
      caption.textContent = "Swap the interface, the agents or where they run. dac-plane keeps the record.";
      return;
    }
    loop(run);
  }

  narrow.addEventListener("change", start);
  still.addEventListener("change", start);
  start();
})();
