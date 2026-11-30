Before the first run, point PI at your model endpoint: any server with an
OpenAI-compatible API (llama.cpp's llama-server, vLLM, Ollama, LM Studio).
Until you do, `island check`, `up` and `run` stop with "resolving
model.example": that name is a placeholder, reserved so it can never resolve.

Where the endpoint is: one field, in {{.Dir}}/island.json.

  "routes": [{"host": "model", "port": 80, "upstream": "model.example:8080"}]

Replace model.example:8080 with the server's name or address and its port.
It is resolved on this machine; loopback is refused (a container can't reach
this machine's localhost that way). Leave "host" and "port" alone: PI always
calls http://model/v1, and the route carries that to the upstream. To move
to another server later, change "upstream" again and run `island up`.

What it serves: agent/models.json and agent/settings.json.

- agent/models.json: set "id" to the model name the server serves, and
  "contextWindow" and "maxTokens" to what it is configured for. Add an entry
  per model.
- agent/settings.json: set "defaultModel" to one of those ids.

An https endpoint can't go behind another name, since its certificate is for
its own. Use that name as the route's "host" with port 443 and no
"upstream", and https://<that name>/v1 as "baseUrl" in agent/models.json.
If it needs a key, don't write the key into models.json, where the session
can read it: make the route an http route, so the key stays on the host
(`"type": "http"`; see the http routes section of the island README or
skill).
