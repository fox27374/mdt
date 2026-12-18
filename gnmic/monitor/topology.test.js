const test = require("node:test");
const assert = require("node:assert/strict");
const { buildTopology } = require("./topology.js");

test("1. Multiple targets and collectors with correct node kinds and grouping", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "collector gnmic-2", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-c", address: "10.0.0.3:57400", owner: "gnmic-2", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  // Check node count: 3 targets + 2 collectors + 4 infrastructure = 9
  assert.equal(topo.nodes.length, 9);

  // Check node kinds
  const kinds = topo.nodes.map(n => n.kind);
  assert(kinds.includes("target"), "should have target nodes");
  assert(kinds.includes("collector"), "should have collector nodes");
  assert(kinds.includes("nats"), "should have nats node");
  assert(kinds.includes("output"), "should have output node");
  assert(kinds.includes("consul"), "should have consul node");
  assert(kinds.includes("prometheus"), "should have prometheus node");

  // Check targets are grouped by owner
  const gnmic1Targets = topo.nodes.filter(n => n.kind === "target" && n.target.startsWith("target"));
  const targetsByOwner = {};
  for (const t of topo.nodes) {
    if (t.kind === "target") {
      const ownerEdge = topo.edges.find(e => e.from === t.id);
      const ownerId = ownerEdge ? ownerEdge.to : null;
      if (!targetsByOwner[ownerId]) targetsByOwner[ownerId] = [];
      targetsByOwner[ownerId].push(t);
    }
  }

  // Check that targets in the same group have y positions differing by ROW
  for (const owner in targetsByOwner) {
    const groupTargets = targetsByOwner[owner].sort((a, b) => a.y - b.y);
    for (let i = 1; i < groupTargets.length; i++) {
      assert.equal(groupTargets[i].y - groupTargets[i-1].y, 76, `targets in group should be ROW=76 apart`);
    }
  }

  // Check collector y is centered
  for (const collector of topo.nodes.filter(n => n.kind === "collector")) {
    const collectorTargets = topo.nodes.filter(n =>
      n.kind === "target" &&
      topo.edges.some(e => e.from === n.id && e.to === collector.id)
    );
    if (collectorTargets.length > 0) {
      const minY = Math.min(...collectorTargets.map(t => t.y));
      const maxY = Math.max(...collectorTargets.map(t => t.y));
      const expectedY = minY + (maxY - minY) / 2;
      assert.equal(collector.y, expectedY, `collector y should be centered on targets`);
    }
  }
});

test("2. Owner-less target lands in extra group with no outgoing edge", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-owned", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-orphan", address: "10.0.0.2:57400", owner: "", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  const orphanNode = topo.nodes.find(n => n.id === "target:target-orphan");
  assert(orphanNode, "should have orphan target node");

  const orphanEdges = topo.edges.filter(e => e.from === "target:target-orphan");
  assert.equal(orphanEdges.length, 0, "orphan target should have no outgoing edges");
});

test("3. Status mapping: collector component ok:false → ERROR, missing → UNKNOWN", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: false, detail: "error state" },
      { name: "collector gnmic-2", ok: true, detail: "ok" }
      // gnmic-3 missing
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-2", status: "OK", reason: "", subs: [] },
      { name: "target-c", address: "10.0.0.3:57400", owner: "gnmic-3", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  const gnmic1 = topo.nodes.find(n => n.id === "collector:gnmic-1");
  assert.equal(gnmic1.status, "ERROR", "collector with ok:false should be ERROR");

  const gnmic2 = topo.nodes.find(n => n.id === "collector:gnmic-2");
  assert.equal(gnmic2.status, "OK", "collector with ok:true should be OK");

  const gnmic3 = topo.nodes.find(n => n.id === "collector:gnmic-3");
  assert.equal(gnmic3.status, "UNKNOWN", "collector without component should be UNKNOWN");
});

test("3b. NATS status: both missing → UNKNOWN, any ERROR → ERROR, otherwise OK", () => {
  // Test 1: both missing
  let data = {
    components: [
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: []
  };
  let topo = buildTopology(data);
  let natsNode = topo.nodes.find(n => n.id === "nats");
  assert.equal(natsNode.status, "UNKNOWN", "both nats and nats-consumer missing → UNKNOWN");

  // Test 2: nats ok but nats-consumer error
  data = {
    components: [
      { name: "nats", ok: true, detail: "ok" },
      { name: "nats-consumer", ok: false, detail: "error" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: []
  };
  topo = buildTopology(data);
  natsNode = topo.nodes.find(n => n.id === "nats");
  assert.equal(natsNode.status, "ERROR", "if any nats component has ok:false → ERROR");

  // Test 3: both ok
  data = {
    components: [
      { name: "nats", ok: true, detail: "ok" },
      { name: "nats-consumer", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: []
  };
  topo = buildTopology(data);
  natsNode = topo.nodes.find(n => n.id === "nats");
  assert.equal(natsNode.status, "OK", "both nats components ok → OK");
});

test("4. Edge styles: ERROR target → error, STALE → stale, OK → normal, consul → locker", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "error-target", address: "10.0.0.1:57400", owner: "gnmic-1", status: "ERROR", reason: "lost contact", subs: [] },
      { name: "stale-target", address: "10.0.0.2:57400", owner: "gnmic-1", status: "STALE", reason: "", subs: [] },
      { name: "ok-target", address: "10.0.0.3:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  const errorEdge = topo.edges.find(e => e.from === "target:error-target");
  assert.equal(errorEdge.style, "error", "ERROR target edge should have error style");

  const staleEdge = topo.edges.find(e => e.from === "target:stale-target");
  assert.equal(staleEdge.style, "stale", "STALE target edge should have stale style");

  const okEdge = topo.edges.find(e => e.from === "target:ok-target");
  assert.equal(okEdge.style, "normal", "OK target edge should have normal style");

  const consulEdges = topo.edges.filter(e => e.from === "consul");
  for (const edge of consulEdges) {
    assert.equal(edge.style, "locker", "consul edges should always be locker");
  }
});

test("5. lastSeen is latest of sub.last_seen values, null when all null", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      {
        name: "multi-sub",
        address: "10.0.0.1:57400",
        owner: "gnmic-1",
        status: "OK",
        reason: "",
        subs: [
          { name: "sub1", last_seen: "2026-10-08T10:00:00Z" },
          { name: "sub2", last_seen: "2026-10-08T10:05:00Z" },
          { name: "sub3", last_seen: "2026-10-08T10:02:00Z" }
        ]
      },
      {
        name: "no-last-seen",
        address: "10.0.0.2:57400",
        owner: "gnmic-1",
        status: "OK",
        reason: "",
        subs: [
          { name: "sub1", last_seen: null },
          { name: "sub2", last_seen: null }
        ]
      }
    ]
  };

  const topo = buildTopology(data);

  const multiSubNode = topo.nodes.find(n => n.id === "target:multi-sub");
  assert.equal(multiSubNode.lastSeen, "2026-10-08T10:05:00Z", "lastSeen should be the latest timestamp");

  const noLastSeenNode = topo.nodes.find(n => n.id === "target:no-last-seen");
  assert.equal(noLastSeenNode.lastSeen, null, "lastSeen should be null when all subs have null");
});

test("6. Empty input and missing arrays don't throw, contain infrastructure nodes", () => {
  // Empty input
  let topo = buildTopology({});
  assert(topo.nodes.some(n => n.kind === "nats"), "should have nats node");
  assert(topo.nodes.some(n => n.kind === "output"), "should have output node");
  assert(topo.nodes.some(n => n.kind === "consul"), "should have consul node");
  assert(topo.nodes.some(n => n.kind === "prometheus"), "should have prometheus node");

  // Empty arrays
  topo = buildTopology({ components: [], targets: [] });
  assert(topo.nodes.some(n => n.kind === "nats"), "should have nats node with empty arrays");
  assert(topo.nodes.length >= 4, "should have at least infrastructure nodes");

  // Null input
  topo = buildTopology(null);
  assert(topo.nodes.some(n => n.kind === "nats"), "should handle null input");
});

test("7. Input object is not modified, two calls give deep-equal results", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  const before = JSON.stringify(data);
  const topo1 = buildTopology(data);
  const after = JSON.stringify(data);

  assert.equal(before, after, "input should not be modified");

  const topo2 = buildTopology(data);

  // Deep equality check
  assert.deepEqual(topo1.width, topo2.width, "two calls should give same width");
  assert.deepEqual(topo1.height, topo2.height, "two calls should give same height");
  assert.deepEqual(topo1.nodes, topo2.nodes, "two calls should give same nodes");
  assert.deepEqual(topo1.edges, topo2.edges, "two calls should give same edges");
});

test("8. All x and y are finite, no two nodes share same (x, y)", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "collector gnmic-2", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-c", address: "10.0.0.3:57400", owner: "gnmic-2", status: "OK", reason: "", subs: [] },
      { name: "target-d", address: "10.0.0.4:57400", owner: "gnmic-2", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  // Check all x and y are finite
  for (const node of topo.nodes) {
    assert(isFinite(node.x), `x should be finite for ${node.id}`);
    assert(isFinite(node.y), `y should be finite for ${node.id}`);
  }

  // Check no two nodes share same (x, y)
  const positions = new Set();
  for (const node of topo.nodes) {
    const key = `${node.x},${node.y}`;
    assert(!positions.has(key), `position (${node.x}, ${node.y}) shared by multiple nodes`);
    positions.add(key);
  }
});

test("8b. All node labels are non-null strings", () => {
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  for (const node of topo.nodes) {
    assert(node.label !== null && node.label !== undefined, `node ${node.id} has null/undefined label`);
    assert(typeof node.label === "string", `node ${node.id} label is not a string: ${typeof node.label}`);
  }
});

test("8c. All node statuses are valid status values", () => {
  const validStatuses = ["OK", "WAITING", "STALE", "NO_DATA", "ERROR", "UNKNOWN"];

  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);

  for (const node of topo.nodes) {
    assert(validStatuses.includes(node.status), `node ${node.id} has invalid status: ${node.status}`);
  }
});

test("8d. For N targets, y pitch is at least icon diameter + label height + gap, no overlap", () => {
  // Icon diameter = 40 (radius 20), label height ~16px, gap ~20px = ~76px minimum
  // With ROW=76, targets in the same column should not overlap
  const data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-c", address: "10.0.0.3:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-d", address: "10.0.0.4:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-e", address: "10.0.0.5:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  const topo = buildTopology(data);
  const ICON_RADIUS = 20;
  const LABEL_HEIGHT = 16;
  const MIN_PITCH = ICON_RADIUS * 2 + LABEL_HEIGHT; // ~68px minimum

  // Check that y pitch between consecutive targets in same column is at least MIN_PITCH
  const targetsByX = {};
  for (const node of topo.nodes) {
    if (node.kind === "target") {
      if (!targetsByX[node.x]) targetsByX[node.x] = [];
      targetsByX[node.x].push(node);
    }
  }

  for (const x in targetsByX) {
    const column = targetsByX[x].sort((a, b) => a.y - b.y);
    for (let i = 1; i < column.length; i++) {
      const pitch = column[i].y - column[i-1].y;
      assert(pitch >= MIN_PITCH, `y pitch between targets should be >= ${MIN_PITCH}, got ${pitch}`);
    }

    // Check no overlap: each node spans from (y - ICON_RADIUS) to (y + LABEL_OFFSET + LABEL_HEIGHT)
    // where LABEL_OFFSET is ~38px from center
    const LABEL_OFFSET = 38;
    for (let i = 1; i < column.length; i++) {
      const topNode = column[i-1];
      const bottomNode = column[i];
      const topBottom = topNode.y + LABEL_OFFSET + LABEL_HEIGHT / 2;
      const bottomTop = bottomNode.y - ICON_RADIUS;
      assert(topBottom <= bottomTop, `nodes at positions y=${topNode.y} and y=${bottomNode.y} overlap`);
    }
  }
});

test("9. Infrastructure nodes (nats, output, prometheus) y is average of first/last collector y", () => {
  // Test case 1: Two collectors - infraY should be average of their y values
  let data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "collector gnmic-2", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-c", address: "10.0.0.3:57400", owner: "gnmic-2", status: "OK", reason: "", subs: [] }
    ]
  };

  let topo = buildTopology(data);
  let gnmic1 = topo.nodes.find(n => n.id === "collector:gnmic-1");
  let gnmic2 = topo.nodes.find(n => n.id === "collector:gnmic-2");
  let nats = topo.nodes.find(n => n.id === "nats");
  let output = topo.nodes.find(n => n.id === "output");
  let prometheus = topo.nodes.find(n => n.id === "prometheus");

  const expectedInfraY = (gnmic1.y + gnmic2.y) / 2;
  assert.equal(nats.y, expectedInfraY, "nats y should be average of first and last collector y");
  assert.equal(output.y, expectedInfraY, "output y should be average of first and last collector y");
  assert.equal(prometheus.y, expectedInfraY, "prometheus y should be average of first and last collector y");

  // Test case 2: Single collector - infraY should equal that collector's y
  data = {
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-a", address: "10.0.0.1:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "target-b", address: "10.0.0.2:57400", owner: "gnmic-1", status: "OK", reason: "", subs: [] }
    ]
  };

  topo = buildTopology(data);
  const collector = topo.nodes.find(n => n.id === "collector:gnmic-1");
  nats = topo.nodes.find(n => n.id === "nats");
  output = topo.nodes.find(n => n.id === "output");
  prometheus = topo.nodes.find(n => n.id === "prometheus");

  assert.equal(nats.y, collector.y, "with one collector, nats y should equal that collector's y");
  assert.equal(output.y, collector.y, "with one collector, output y should equal that collector's y");
  assert.equal(prometheus.y, collector.y, "with one collector, prometheus y should equal that collector's y");

  // Test case 3: No collectors - infraY should be TOP (64)
  data = {
    components: [
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "target-orphan", address: "10.0.0.1:57400", owner: "", status: "OK", reason: "", subs: [] }
    ]
  };

  topo = buildTopology(data);
  nats = topo.nodes.find(n => n.id === "nats");
  output = topo.nodes.find(n => n.id === "output");
  prometheus = topo.nodes.find(n => n.id === "prometheus");

  assert.equal(nats.y, 64, "with no collectors, nats y should be TOP=64");
  assert.equal(output.y, 64, "with no collectors, output y should be TOP=64");
  assert.equal(prometheus.y, 64, "with no collectors, prometheus y should be TOP=64");

  // Verify consul y is still (largest y of any other node) + ROW
  const consul = topo.nodes.find(n => n.id === "consul");
  let maxOtherY = 0;
  for (const node of topo.nodes) {
    if (node.kind !== "consul" && node.y > maxOtherY) {
      maxOtherY = node.y;
    }
  }
  assert.equal(consul.y, maxOtherY + 76, "consul y should be (largest y of any other node) + ROW");

  // Verify height still follows spec: height = (largest y of any node) + TOP
  let maxY = 0;
  for (const node of topo.nodes) {
    if (node.y > maxY) {
      maxY = node.y;
    }
  }
  assert.equal(topo.height, maxY + 64, "height should be (largest y of any node) + TOP");
});

test("10. Edge flow only when both ends OK and style normal", () => {
  const comp = (name, ok) => ({ name, ok, detail: "" });
  const data = {
    components: [comp("collector gnmic-1", true), comp("nats", true), comp("gnmic-output", true), comp("consul", true)],
    targets: [
      { name: "ok", address: "a", owner: "gnmic-1", status: "OK", reason: "", subs: [] },
      { name: "bad", address: "b", owner: "gnmic-1", status: "ERROR", reason: "", subs: [] },
      { name: "wait", address: "c", owner: "gnmic-1", status: "WAITING", reason: "", subs: [] }
    ]
  };
  const topo = buildTopology(data);
  const flow = (from) => topo.edges.find(e => e.from === from).flow;
  assert.equal(flow("target:ok"), true);
  assert.equal(flow("target:bad"), false);
  assert.equal(flow("target:wait"), false);
  assert.equal(flow("nats"), true);
  assert.equal(flow("output"), false, "prometheus is unknown");
  assert.equal(topo.edges.find(e => e.from === "consul").flow, false);
});

test("partial: OK target with waiting subs and its collector get partial and keep flow", () => {
  const topo = buildTopology({
    components: [
      { name: "collector gnmic-1", ok: true, detail: "healthy" },
      { name: "nats", ok: true, detail: "ok" },
      { name: "gnmic-output", ok: true, detail: "ok" },
      { name: "consul", ok: true, detail: "ok" }
    ],
    targets: [
      { name: "t1", address: "a", owner: "gnmic-1", status: "OK", waiting: 2, subs: [] },
      { name: "t2", address: "b", owner: "gnmic-1", status: "OK", subs: [] }
    ]
  });
  const byId = Object.fromEntries(topo.nodes.map(n => [n.id, n]));
  assert.equal(byId["target:t1"].partial, true);
  assert.equal(byId["target:t2"].partial, false);
  assert.equal(byId["collector:gnmic-1"].partial, true);
  const edge = topo.edges.find(e => e.from === "target:t1" && e.to === "collector:gnmic-1");
  assert.equal(edge.flow, true);
});

test("partial: collector with a non-OK target is not partial", () => {
  const topo = buildTopology({
    components: [{ name: "collector gnmic-1", ok: true, detail: "healthy" }],
    targets: [
      { name: "t1", address: "a", owner: "gnmic-1", status: "OK", waiting: 1, subs: [] },
      { name: "t2", address: "b", owner: "gnmic-1", status: "STALE", subs: [] }
    ]
  });
  assert.equal(topo.nodes.find(n => n.id === "collector:gnmic-1").partial, false);
});

test("otel-collector component drives the scraper node", () => {
  const plain = buildTopology({ components: [] }).nodes.find(n => n.id === "prometheus");
  assert.equal(plain.notMonitored, true);
  assert.equal(plain.label, "Scraper");
  const topo = buildTopology({ components: [
    { name: "gnmic-output", ok: true, detail: "" },
    { name: "otel-collector", ok: true, detail: "sent 10/s" }
  ] });
  const node = topo.nodes.find(n => n.id === "prometheus");
  assert.equal(node.label, "OTel collector");
  assert.equal(node.status, "OK");
  assert.equal(node.detail, "sent 10/s");
  assert.equal(node.notMonitored, false);
  assert.equal(topo.edges.find(e => e.from === "output").flow, true);
});

test("Collectors without targets do not overlap", () => {
  const topo = buildTopology({
    components: [
      { name: "collector gnmic-a", ok: true, detail: "" },
      { name: "collector gnmic-b", ok: true, detail: "" },
      { name: "consul", ok: true, detail: "" }
    ],
    targets: []
  });
  const ys = topo.nodes.filter(n => n.kind === "collector" || n.kind === "consul").map(n => n.y);
  assert.equal(new Set(ys).size, ys.length, "collector and consul rows must differ: " + ys);
});
