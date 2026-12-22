import { execFileSync } from "node:child_process";
import { readFileSync, readdirSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const started = performance.now();

// One package load, including build constraints and test imports. Never keep a
// package allowlist: a newly added package must participate on the first run.
const format = '{{.ImportPath}}|{{.Dir}}|{{join .Imports ","}}|{{join .TestImports ","}}|{{join .XTestImports ","}}';
const metadata = execFileSync("go", ["list", "-f", format, "./..."], { encoding: "utf8" });
const metadataSeconds = (performance.now() - started) / 1000;
const count = Number(process.argv[2]);
const databaseCount = Number(process.argv[4] || 1);
if (!Number.isInteger(count) || !Number.isInteger(databaseCount) || databaseCount < 1 || databaseCount > count) {
  throw new Error("database cluster count must fit within the test shards");
}
const exclude = process.argv[3] ? new RegExp(process.argv[3]) : null;
const history = JSON.parse(readFileSync(new URL("../ci-package-times.json", import.meta.url), "utf8"));
const platform = process.env.QCH_CI_PLATFORM || "debian";
const platformHistory = history[platform] || {};
const testHistory = platformHistory.tests && typeof platformHistory.tests === "object" ? platformHistory.tests : {};

const moduleRelative = name => name.replace(/^github\.com\/qimaoww\/qcontrolhub\/?/, "");

const packages = metadata.trim().split("\n").filter(Boolean).map(line => {
  const [name, directory, ...imports] = line.split("|");
  const files = readdirSync(directory).filter(file => file.endsWith(".go"));
  const sources = files.map(file => readFileSync(`${directory}/${file}`, "utf8"));
  const tests = sources.reduce((sum, source) => sum + (source.match(/^func (Test|Fuzz|Benchmark)/gm)?.length || 0), 0);
  const rel = moduleRelative(name);
  const knownSeconds = typeof platformHistory[rel] === "number" ? platformHistory[rel] : null;
  return {
    name,
    rel,
    imports: imports.flatMap(value => value.split(",")),
    database: name.endsWith("/internal/testdb") || sources.some(source => source.includes("QCH_TEST_DATABASE_URL")),
    seconds: knownSeconds ?? Math.max(1, tests * 0.25),
  };
});

// Conservatively follow helper imports too. A new integration package may use
// testdb without spelling out the environment variable itself.
const database = new Set(packages.filter(pkg => pkg.database).map(pkg => pkg.name));
let changed;
do {
  changed = false;
  for (const pkg of packages) if (!database.has(pkg.name) && pkg.imports.some(name => database.has(name))) {
    database.add(pkg.name);
    changed = true;
  }
} while (changed);

const selected = packages.filter(pkg => !exclude?.test(pkg.name));
if (!selected.length) throw new Error("no Go packages selected for the test shards");

function listPackageTests(pkgName) {
  let output;
  try {
    output = execFileSync("go", ["test", "-list", ".", pkgName], { encoding: "utf8" });
  } catch {
    return null;
  }
  const names = [];
  for (const raw of output.split(/\r?\n/)) {
    const line = raw.trim();
    if (!line || line.startsWith("ok ") || line.startsWith("? ")) continue;
    if (/^(Test|Fuzz|Example)[A-Za-z0-9_]*$/.test(line)) names.push(line);
  }
  return [...new Set(names)].sort();
}

function escapeRegex(value) {
  return value.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function splitHeavyPackage(pkg, groupCount) {
  const discovered = listPackageTests(pkg.name);
  if (!discovered || discovered.length < groupCount) {
    return [{ id: pkg.name, pkg: pkg.name, run: "", seconds: pkg.seconds, database: database.has(pkg.name), tests: discovered || [] }];
  }
  const known = testHistory[pkg.rel] || {};
  const knownSum = discovered.reduce((sum, testName) => sum + (typeof known[testName] === "number" ? known[testName] : 0), 0);
  const unknownCount = discovered.filter(testName => typeof known[testName] !== "number").length;
  const fallbackWeight = unknownCount > 0 ? Math.max(0.25, (pkg.seconds - knownSum) / unknownCount) : 0.25;
  const weighted = discovered.map(testName => ({
    name: testName,
    seconds: typeof known[testName] === "number" ? known[testName] : fallbackWeight,
  })).sort((a, b) => b.seconds - a.seconds || a.name.localeCompare(b.name));

  const groups = Array.from({ length: groupCount }, () => ({ seconds: 0, tests: [] }));
  for (const entry of weighted) {
    const target = groups.reduce((best, group) => group.seconds < best.seconds ? group : best);
    target.seconds += entry.seconds;
    target.tests.push(entry.name);
  }
  const nonEmpty = groups.filter(group => group.tests.length > 0);
  if (nonEmpty.length < 2) {
    return [{ id: pkg.name, pkg: pkg.name, run: "", seconds: pkg.seconds, database: database.has(pkg.name), tests: discovered }];
  }
  // Verify exact disjoint partition over every discovered test.
  const union = nonEmpty.flatMap(group => group.tests).sort();
  if (new Set(union).size !== union.length || JSON.stringify(union) !== JSON.stringify(discovered)) {
    throw new Error(`sub-package split for ${pkg.name} did not cover every discovered test exactly once`);
  }
  return nonEmpty.map((group, index) => {
    const sorted = [...group.tests].sort();
    return {
      id: `${pkg.name}#${index + 1}/${nonEmpty.length}`,
      pkg: pkg.name,
      run: `^(${sorted.map(escapeRegex).join("|")})$`,
      seconds: group.seconds,
      database: database.has(pkg.name),
      tests: sorted,
    };
  });
}

function buildUnits(pool, poolSize) {
  const total = pool.reduce((sum, pkg) => sum + pkg.seconds, 0);
  const target = poolSize > 1 ? total / poolSize : Infinity;
  const units = [];
  for (const pkg of pool) {
    // Split any heavy package across the pool when keeping it whole would leave
    // one shard disproportionately heavier than the pool average.
    if (poolSize > 1 && pkg.seconds >= Math.max(35, target * 0.45)) {
      const desired = Math.min(poolSize, Math.max(2, Math.ceil(pkg.seconds / Math.max(target * 0.9, 1))));
      units.push(...splitHeavyPackage(pkg, desired));
    } else {
      units.push({ id: pkg.name, pkg: pkg.name, run: "", seconds: pkg.seconds, database: database.has(pkg.name), tests: [] });
    }
  }
  return units;
}

const shards = Array.from({ length: count }, () => ({ seconds: 0, packages: [], units: [] }));
function assignUnit(shard, unit) {
  shard.seconds += unit.seconds;
  shard.units.push({ pkg: unit.pkg, run: unit.run, seconds: Number(unit.seconds.toFixed(2)), testCount: unit.tests.length });
  shard.packages.push(unit.run ? `${unit.pkg}::${unit.run}` : unit.pkg);
}

// A database shard owns a separate PostgreSQL cluster, not just a database.
// Keep units sequential within it so migration locks and xmin cannot affect
// another package's HOT/VACUUM measurements. One cluster remains the default.
const lightest = candidates => candidates.reduce((best, shard) => shard.seconds < best.seconds ? shard : best);
const databaseShards = shards.slice(0, databaseCount);
const nonDatabaseCount = count - databaseCount;
const databasePool = selected.filter(pkg => database.has(pkg.name)).sort((a, b) => b.seconds - a.seconds || a.name.localeCompare(b.name));
const nonDatabasePool = selected.filter(pkg => !database.has(pkg.name)).sort((a, b) => b.seconds - a.seconds || a.name.localeCompare(b.name));

const databaseUnits = buildUnits(databasePool, databaseCount)
  .sort((a, b) => b.seconds - a.seconds || a.id.localeCompare(b.id));
for (const unit of databaseUnits) assignUnit(lightest(databaseShards), unit);

const nonDatabaseCandidates = nonDatabaseCount > 0 ? shards.slice(databaseCount) : shards;
const nonDatabaseUnits = buildUnits(nonDatabasePool, Math.max(1, nonDatabaseCount > 0 ? nonDatabaseCount : count))
  .sort((a, b) => b.seconds - a.seconds || a.id.localeCompare(b.id));
for (const unit of nonDatabaseUnits) assignUnit(lightest(nonDatabaseCandidates), unit);

// Verify every selected package appears at least once and whole packages stay unique.
const coveredPackages = [...new Set(shards.flatMap(shard => shard.units.map(unit => unit.pkg)))].sort();
if (JSON.stringify(coveredPackages) !== JSON.stringify(selected.map(pkg => pkg.name).sort())) {
  throw new Error("shard assignment did not cover every selected package");
}
const wholePackageCounts = new Map();
for (const shard of shards) {
  for (const unit of shard.units) {
    if (!unit.run) wholePackageCounts.set(unit.pkg, (wholePackageCounts.get(unit.pkg) || 0) + 1);
  }
}
for (const [pkgName, occurrences] of wholePackageCounts) {
  if (occurrences !== 1) throw new Error(`whole package ${pkgName} assigned ${occurrences} times`);
}

const plannerSeconds = (performance.now() - started) / 1000;
const splitCount = [...new Set([...databaseUnits, ...nonDatabaseUnits].filter(unit => unit.run).map(unit => unit.pkg))].length;
console.error(`package plan: ${selected.length}/${packages.length} packages (${splitCount} split), metadata=${metadataSeconds.toFixed(3)}s, total=${plannerSeconds.toFixed(3)}s`);
if (process.env.QCH_CI_REPORT_DIR) {
  mkdirSync(process.env.QCH_CI_REPORT_DIR, { recursive: true });
  writeFileSync(join(process.env.QCH_CI_REPORT_DIR, "shard-plan.json"), JSON.stringify({
    metadataSeconds, plannerSeconds, packageCount: packages.length,
    selectedCount: selected.length, databaseClusterCount: databaseCount, splitPackages: splitCount,
    excluded: packages.filter(pkg => !selected.includes(pkg)).map(pkg => pkg.name), shards,
  }, null, 2) + "\n");
}
for (const shard of shards) process.stdout.write(`${shard.seconds.toFixed(2)}\t${shard.packages.join(" ")}\n`);
