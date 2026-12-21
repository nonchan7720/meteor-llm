// Writes the golden cases of package localjev from LocalJev's own code (github.com/githubnext/localjev, MIT).
//
// Run it from the repository root, in Bun's image pinned by digest, offline, on a checkout of LocalJev's pinned commit:
//
//   git clone https://github.com/githubnext/localjev /tmp/localjev
//   git -C /tmp/localjev checkout 3f23e36e1a3bff46c7e83e8e3781d3512bc82021
//   docker run --rm --network none --user "$(id -u):$(id -g)" \
//       -v /tmp/localjev:/localjev:ro -v "$PWD/pkg/domain/decisions/localjev:/pkg" \
//       oven/bun@sha256:01967713f1169462f5d7a800801b3371a1061262bb44b9425a9049cee5d8eed8 \
//       bun run /pkg/testdata/gen/gen.ts /localjev /pkg/testdata
//
// It checks the sha256 of LocalJev's sources against the pinned ones first. Everything is LocalJev's code run as is:
// the flows go through LocalJevApp (request validation, requestSeed) and Engine.decide with a fake fetch that records
// the bodies LocalJev sends and answers with the cases' replies; the other files call its exported functions
// (prepareQuestions, buildSystemPrompt, buildOutputSchema, decodeAnswers, confidence) and Engine's groups. The only
// code of this script's own is the fake fetch, the case generators and hybridSeed (meteor-llm's seed rule; see seeds).

import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import {
  CONFIDENCE_CASES,
  DECODE_CASES,
  EXTRACT_CASES,
  FLOWS,
  GROUP_CASES,
  QUESTION_SETS,
  type Reply,
  SIZED,
  STATES,
  sized,
} from "./cases";

const [root = "/localjev", out = "/pkg/testdata"] = process.argv.slice(2);

const PINNED: Record<string, string> = {
  "src/config.ts": "6338dc551151112ea7a7036e02a7b9b1ce36580ff987681380783dd4d72e5dd6",
  "src/engine.ts": "74b2c583cf5776d7b8f2fece99e02f98bd7c71eb12be548f2fe0b6f944bb0c4f",
  "src/server.ts": "49ae816d7f1fdedf524b57232766903cb340b8d8932281d07aec7a49a5de9193",
  "src/types.ts": "850eb1603808ae92c3db2d43dee77e2b62b5de8860edb34196c5a9107f69b8bc",
};
for (const [file, sum] of Object.entries(PINNED)) {
  const got = createHash("sha256").update(readFileSync(join(root, file))).digest("hex");
  if (got !== sum) throw new Error(`${file} is not LocalJev 3f23e36e: sha256 ${got}`);
}

const config = await import(join(root, "src/config.ts"));
const engineModule = await import(join(root, "src/engine.ts"));
const types = await import(join(root, "src/types.ts"));
const server = await import(join(root, "src/server.ts"));
const { Engine, buildOutputSchema, buildSystemPrompt, confidence, decodeAnswers, prepareQuestions } = engineModule;

function write(name: string, value: unknown): void {
  writeFileSync(join(out, name), JSON.stringify(value, null, 1) + "\n");
}

function questionsText(name: string): string {
  if (name.startsWith("sized:")) return sized(SIZED[name]!);
  const text = QUESTION_SETS[name];
  if (text === undefined) throw new Error(`no question set ${name}`);
  return text;
}

// the questions as LocalJev's request validation leaves them
function validated(questions: string): Record<string, unknown> {
  return types.validateSystemOneRequest({ model: "jev-latest", state: "x", questions: JSON.parse(questions) }).questions;
}

// a deterministic pseudo-random generator for the generated cases
let rngState = 20261220;
function rnd(): number {
  rngState = (Math.imul(rngState, 1103515245) + 12345) >>> 0;
  return rngState / 4294967296;
}

// ---------------------------------------------------------------------------------------------------------------
// flows: whole decisions through LocalJevApp and Engine

function validAnswer(body: any, call: number): string {
  const schema = body.response_format.json_schema.schema.properties.answers;
  const answers: Record<string, unknown> = {};
  schema.required.forEach((id: string, index: number) => {
    const property = schema.properties[id];
    if (property.type === "number") {
      answers[id] = ((index * 37 + call * 11) % 101) / 100;
      return;
    }
    const weights = Array.from({ length: property.minItems }, (_, k) => ((k * 7 + index * 3 + call) % 5) + 1);
    const total = weights.reduce((a, b) => a + b, 0);
    answers[id] = weights.map((w) => Number((w / total).toFixed(3)));
  });
  return JSON.stringify({ answers });
}

async function runFlow(flow: (typeof FLOWS)[number]) {
  const questions = questionsText(flow.questions);
  const state = STATES[flow.state];
  if (state === undefined) throw new Error(`no state ${flow.state}`);
  const settings = config.loadSettings({ upstreamModel: "backend-model", ...(flow.settings ?? {}) });
  const calls: { body: string; reply: unknown }[] = [];
  let next = 0;
  const fetchMock = async (_input: unknown, init?: RequestInit): Promise<Response> => {
    const body = String(init?.body);
    const reply: Reply | undefined = flow.replies[next];
    next += 1;
    if (reply === undefined) throw new Error(`${flow.name}: no reply for call ${next}`);
    if (typeof reply === "object" && "status" in reply) {
      calls.push({ body, reply: { status: reply.status } });
      return new Response("upstream failure", { status: reply.status });
    }
    let payload: unknown;
    if (typeof reply === "string") {
      const content = reply === "@all" ? validAnswer(JSON.parse(body), calls.length) : reply;
      payload = { choices: [{ message: { content }, finish_reason: "stop" }], usage: { prompt_tokens: 10, completion_tokens: 5 } };
    } else {
      payload = reply.payload;
    }
    calls.push({ body, reply: { payload } });
    return Response.json(payload);
  };
  const engine = new Engine(settings, fetchMock);
  let seed = -1;
  let result: unknown = null;
  const recorder = {
    async decide(q: unknown, s: unknown, requestSeed: number) {
      seed = requestSeed;
      const decided = await engine.decide(q, s, requestSeed);
      result = { answers: JSON.stringify(decided.answers), input_tokens: decided.inputTokens, output_tokens: decided.outputTokens };
      return decided;
    },
  };
  const app = new server.LocalJevApp(settings, recorder);
  const request = `{"model":"jev-latest","state":${state},"questions":${questions}}`;
  const response = await app.fetch(
    new Request("http://localhost/v1/systemone", { method: "POST", headers: { "content-type": "application/json" }, body: request }),
  );
  const text = await response.text();
  if (next !== flow.replies.length) throw new Error(`${flow.name}: ${flow.replies.length - next} replies unused`);
  if (seed < 0) throw new Error(`${flow.name}: rejected: ${text}`);
  const parsed = JSON.parse(text);
  return {
    name: flow.name,
    questions,
    state,
    settings: settings_of(settings),
    seed,
    calls,
    status: response.status,
    result: response.status === 200 ? result : null,
    error: response.status === 200 ? null : parsed.detail.message,
  };
}

function settings_of(s: any) {
  return {
    model: s.upstreamModel,
    temperature: s.temperature,
    max_tokens: s.maxOutputTokens,
    malformed_retries: s.malformedRetries,
    questions_per_call: s.questionsPerCall,
    outcomes_per_call: s.outcomesPerCall,
  };
}

const flows = [];
for (const flow of FLOWS) flows.push(await runFlow(flow));
write("flows.json", flows);

// ---------------------------------------------------------------------------------------------------------------
// prompts: buildSystemPrompt and buildOutputSchema

const prompts = [];
for (const name of [...Object.keys(QUESTION_SETS), ...Object.keys(SIZED)]) {
  const questions = questionsText(name);
  const prepared = prepareQuestions(validated(questions));
  prompts.push({
    name,
    questions,
    ids: prepared.map((q: any) => q.internalId),
    prompt: buildSystemPrompt(prepared),
    schema: JSON.stringify(buildOutputSchema(prepared)),
  });
}
write("prompts.json", prompts);

// ---------------------------------------------------------------------------------------------------------------
// groups: Engine's groups

const groups = GROUP_CASES.map((c) => {
  const questions = sized(c.spec);
  const engine = new Engine(config.loadSettings({ questionsPerCall: c.questionsPerCall, outcomesPerCall: c.outcomesPerCall }));
  const grouped = engine["groups"](prepareQuestions(validated(questions)));
  return {
    questions,
    questions_per_call: c.questionsPerCall,
    outcomes_per_call: c.outcomesPerCall,
    groups: grouped.map((g: any[]) => g.map((q) => q.internalId)),
  };
});
write("groups.json", groups);

// ---------------------------------------------------------------------------------------------------------------
// decode: decodeAnswers on parsed objects

const decode = DECODE_CASES.map((c) => {
  const questions = questionsText(c.questions ?? "basic");
  const prepared = prepareQuestions(validated(questions));
  try {
    return { name: c.name, questions, raw: c.raw, answers: JSON.stringify(decodeAnswers(JSON.parse(c.raw), prepared)) };
  } catch (error) {
    return { name: c.name, questions, raw: c.raw, error: (error as Error).message };
  }
});
write("decode.json", decode);

// ---------------------------------------------------------------------------------------------------------------
// extract: extractJson then decodeAnswers, through Engine with no retry, on one choice of 2

const extract = [];
for (const text of EXTRACT_CASES) {
  const fetchMock = async () => Response.json({ choices: [{ message: { content: text } }] });
  const engine = new Engine(config.loadSettings({ malformedRetries: 0 }), fetchMock);
  try {
    const decided = await engine.decide(validated(QUESTION_SETS.injection!), "x", 1);
    extract.push({ text, answers: JSON.stringify(decided.answers) });
  } catch (error) {
    const prefix = "model output remained invalid after 1 attempt(s): ";
    const message = (error as Error).message;
    if (!message.startsWith(prefix)) throw error;
    extract.push({ text, error: message.slice(prefix.length) });
  }
}
write("extract.json", extract);

// ---------------------------------------------------------------------------------------------------------------
// confidence

const vectors: number[][] = [...CONFIDENCE_CASES];
for (let n = 0; n < 300; n += 1) {
  const size = 2 + Math.floor(rnd() * 12);
  const raw = Array.from({ length: size }, () => (rnd() < 0.2 ? 0 : rnd()));
  if (raw.every((x) => x === 0)) raw[0] = 1;
  const total = raw.reduce((a, b) => a + b, 0);
  vectors.push(raw.map((x) => x / total));
}
write("confidence.json", vectors.map((p) => ({ p, confidence: confidence(p) })));

// ---------------------------------------------------------------------------------------------------------------
// stringify: JSON.stringify(JSON.parse(text)), how LocalJev writes the state, the instructions and the criteria

const texts: string[] = Object.values(STATES);
const view = new DataView(new ArrayBuffer(8));
for (let n = 0; n < 3000; n += 1) {
  let x: number;
  const pick = rnd();
  if (pick < 0.5) {
    view.setUint32(0, Math.floor(rnd() * 4294967296));
    view.setUint32(4, Math.floor(rnd() * 4294967296));
    x = view.getFloat64(0);
    if (!Number.isFinite(x)) continue;
  } else if (pick < 0.7) {
    x = Math.floor(rnd() * 10 ** Math.floor(rnd() * 25));
  } else {
    x = rnd() * 10 ** (Math.floor(rnd() * 60) - 30);
  }
  const form = rnd();
  texts.push(form < 0.4 ? String(x) : form < 0.7 ? x.toPrecision(1 + Math.floor(rnd() * 21)) : x.toExponential());
}
texts.push("1e21", "1e-7", "999999999999999999999", "0.000001", "-1.5e-7", "123e-20", "1E+2", "0e10", "-0.0", "4.35", "0.1e1");
write("stringify.json", texts.map((text) => ({ text, js: JSON.stringify(JSON.parse(text)) })));

// ---------------------------------------------------------------------------------------------------------------
// collate: localeCompare, which LocalJev's requestSeed sorts keys with, on ASCII keys

const collate = [];
const pool = Array.from({ length: 128 }, (_, c) => String.fromCharCode(c));
const common = "aAbBzZ09_-. ~{}\t".split("");
for (let n = 0; n < 300; n += 1) {
  const keys = new Set<string>();
  const size = 2 + Math.floor(rnd() * 10);
  while (keys.size < size) {
    const length = Math.floor(rnd() * 9);
    let key = "";
    for (let i = 0; i < length; i += 1) {
      const from = rnd() < 0.5 ? common : pool;
      key += from[Math.floor(rnd() * from.length)];
    }
    keys.add(key);
  }
  const input = [...keys];
  collate.push({ input, sorted: [...input].sort((a, b) => a.localeCompare(b)) });
}
write("collate.json", collate);

// ---------------------------------------------------------------------------------------------------------------
// seeds: requestSeed through LocalJevApp. hybridSeed is meteor-llm's rule: keys of an object that are all ASCII are
// sorted with localeCompare, others by UTF-16 code units (meteor-llm has no ICU)

function hybridStringify(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map(hybridStringify).join(",")}]`;
  if (typeof value === "object" && value !== null) {
    const entries = Object.entries(value as Record<string, unknown>);
    const ascii = entries.every(([k]) => /^[\x00-\x7f]*$/.test(k));
    entries.sort(([a], [b]) => (ascii ? a.localeCompare(b) : a < b ? -1 : a > b ? 1 : 0));
    return `{${entries.map(([k, v]) => `${JSON.stringify(k)}:${hybridStringify(v)}`).join(",")}}`;
  }
  return JSON.stringify(value);
}

const seedStates: Record<string, string> = {
  ...STATES,
  keys: `{"b": 1, "B": 2, "a": 3, "_a": 4, "A1": 5, "a1": 6, "a_b": 7, "ab": 8, "aB": 9, "Ab": 10, "-x": 11, " a": 12, "~": 13, "Z": 14}`,
  nonascii: `{"é": 1, "e": 2, "f": 3, "日本": 4, "😀": 5, "！": 6, "a": 7}`,
  ignorable: `{"a\\u0001": 1, "a": 2, "\\u0001a": 3, "b\\t": 4, "b": 5}`,
};
const seeds = [];
for (const [stateName, state] of Object.entries(seedStates)) {
  for (const set of Object.keys(QUESTION_SETS)) {
    const questions = QUESTION_SETS[set]!;
    let seen: { seed: number; hybrid: number } | null = null;
    const recorder = {
      async decide(q: unknown, s: unknown, seed: number) {
        const digest = createHash("sha256").update(hybridStringify([s, q])).digest();
        seen = { seed, hybrid: digest.readUInt32BE(0) };
        return { answers: {}, inputTokens: 0, outputTokens: 0 };
      },
    };
    const app = new server.LocalJevApp(config.loadSettings(), recorder);
    await app.fetch(
      new Request("http://localhost/v1/systemone", {
        method: "POST",
        body: `{"model":"jev-latest","state":${state},"questions":${questions}}`,
      }),
    );
    if (seen === null) throw new Error(`seed ${stateName}/${set}: rejected`);
    const { seed, hybrid } = seen as { seed: number; hybrid: number };
    seeds.push({ name: `${stateName}/${set}`, state, questions, seed, ...(hybrid === seed ? {} : { meteor_seed: hybrid }) });
  }
}
write("seeds.json", seeds);

console.log(`wrote ${flows.length} flows, ${prompts.length} prompts, ${groups.length} groups, ${decode.length} decodes, ` +
  `${extract.length} extracts, ${vectors.length} confidences, ${texts.length} stringifies, ${collate.length} collations, ` +
  `${seeds.length} seeds`);
