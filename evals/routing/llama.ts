// Opt-in local evaluation adapter. The runner sends only its synthetic task.
export {};

const { instructions, prompt, operations } = await Bun.stdin.json();
const response = await fetch("http://127.0.0.1:19874/v1/chat/completions", {
  method: "POST",
  headers: { "Content-Type": "application/json" },
  redirect: "error",
  signal: AbortSignal.timeout(45_000),
  body: JSON.stringify({
    model: "kb-routing-eval",
    messages: [
      { role: "system", content: instructions },
      { role: "user", content: prompt },
    ],
    temperature: 0.2,
    max_tokens: 512,
    response_format: {
      type: "json_schema",
      json_schema: {
        name: "routing_action",
        strict: true,
        schema: {
          type: "object",
          properties: {
            operation: { type: "string", enum: operations },
            argument: { type: "string", maxLength: 96, description: "A search phrase, node identifier or new integer, as required." },
            citation: { type: "string", maxLength: 100, description: "For set or abstain, the supporting path:line. Empty for lookups." },
          },
          required: ["operation", "argument", "citation"],
          additionalProperties: false,
        },
      },
    },
  }),
});
if (!response.ok) throw new Error(`Local llama.cpp returned HTTP ${response.status}`);
const completion = await response.json();
const usage = completion.usage;
console.log(JSON.stringify({
  action: JSON.parse(completion.choices[0].message.content),
  usage: usage ? {
    input: usage.prompt_tokens,
    cachedInput: usage.prompt_tokens_details?.cached_tokens ?? null,
    output: usage.completion_tokens,
  } : null,
}));
