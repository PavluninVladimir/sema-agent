/**
 * Сема для pi: MCP-сервер semaagent как набор инструментов агента.
 *
 * pi не умеет MCP сам, поэтому здесь минимальный клиент MCP поверх stdio:
 * при старте сессии запускается semaagent, у него спрашивается список
 * инструментов, и каждый регистрируется в pi как sema_<имя> с той же
 * JSON-схемой параметров. Вызов инструмента уходит в semaagent как
 * tools/call.
 *
 * Перед вводом проверяется доступ к памяти текущей модели. Текст
 * запроса и вложения остаются в Pi. Доступный контекст попадает в системный
 * промпт, а недоступная память прерывает обработку ввода.
 *
 * Лежит в ~/.pi/agent/extensions/ и загружается в каждую сессию pi.
 * Отключить на один запуск: pi --no-extensions (или -ne).
 */

import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { Type } from "typebox";
import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { homedir } from "node:os";
import { join } from "node:path";

const COMMAND = process.env.SEMA_AGENT_COMMAND || join(homedir(), "go/bin/semaagent");
const MEMORY_GATE_COMMAND = process.env.SEMA_MEMORY_GATE_BIN || join(homedir(), "go/bin/semaagent-memory-gate");
const PROTOCOL_VERSION = "2025-06-18";
// Сколько ждать ответа Семы на один запрос
const REQUEST_TIMEOUT_MS = 120_000;

type Pending = { resolve: (value: any) => void; reject: (error: Error) => void; timer: NodeJS.Timeout };

class McpClient {
	private child: ChildProcessWithoutNullStreams | null = null;
	private nextId = 1;
	private pending = new Map<number, Pending>();
	private buffer = "";

	async start(cwd: string): Promise<void> {
		this.child = spawn(COMMAND, [], {
			cwd,
			env: { ...process.env, PATH: `${join(homedir(), "go/bin")}:${process.env.PATH ?? ""}` },
			stdio: ["pipe", "pipe", "pipe"],
		});
		this.child.stdout.setEncoding("utf8");
		this.child.stdout.on("data", (chunk: string) => this.onData(chunk));
		// Журнал сервера в stderr — не ответы протокола, его не разбираем
		this.child.stderr.on("data", () => undefined);
		this.child.on("exit", (code) => this.failAll(new Error(`semaagent завершился (код ${code})`)));
		this.child.on("error", (error) => this.failAll(error));

		await this.request("initialize", {
			protocolVersion: PROTOCOL_VERSION,
			capabilities: {},
			clientInfo: { name: AGENT_NAME, version: "1.0.0" },
		});
		this.notify("notifications/initialized", {});
	}

	listTools(): Promise<{ tools: Array<{ name: string; description?: string; inputSchema?: object }> }> {
		return this.request("tools/list", {});
	}

	callTool(name: string, args: object): Promise<any> {
		return this.request("tools/call", { name, arguments: args });
	}

	stop(): void {
		this.failAll(new Error("сессия завершена"));
		this.child?.kill();
		this.child = null;
	}

	private request(method: string, params: object): Promise<any> {
		if (!this.child) return Promise.reject(new Error("semaagent не запущен"));
		const id = this.nextId++;
		return new Promise((resolve, reject) => {
			const timer = setTimeout(() => {
				this.pending.delete(id);
				reject(new Error(`Сема не ответила на ${method} за ${REQUEST_TIMEOUT_MS / 1000} с`));
			}, REQUEST_TIMEOUT_MS);
			this.pending.set(id, { resolve, reject, timer });
			this.child!.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
		});
	}

	private notify(method: string, params: object): void {
		this.child?.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method, params })}\n`);
	}

	// Сообщения MCP по stdio — по одному JSON на строку
	private onData(chunk: string): void {
		this.buffer += chunk;
		let newline = this.buffer.indexOf("\n");
		while (newline >= 0) {
			const line = this.buffer.slice(0, newline).trim();
			this.buffer = this.buffer.slice(newline + 1);
			newline = this.buffer.indexOf("\n");
			if (!line) continue;
			let message: any;
			try {
				message = JSON.parse(line);
			} catch {
				continue;
			}
			const waiting = typeof message.id === "number" ? this.pending.get(message.id) : undefined;
			if (!waiting) continue;
			this.pending.delete(message.id);
			clearTimeout(waiting.timer);
			message.error
				? waiting.reject(new Error(message.error.message || "ошибка Семы"))
				: waiting.resolve(message.result);
		}
	}

	private failAll(error: Error): void {
		for (const [id, waiting] of this.pending) {
			clearTimeout(waiting.timer);
			waiting.reject(error);
			this.pending.delete(id);
		}
	}
}

// Имя агента в памяти Семы: по нему видно, откуда пришла сессия
const AGENT_NAME = "pi";
// Хук памяти не должен задерживать работу агента дольше этого
const HOOK_TIMEOUT_MS = 20_000;

/*
  Хук памяти: semaagent -hook <вид> -agent pi, событие — JSON в stdin
  (cwd, source, model, prompt, last_assistant_message — как у Claude Code
  и Codex). Возвращает текст для контекста; при любой беде — пустую
  строку: сессия не должна падать из-за памяти.
*/
type HookFailure = "SPAWN_ERROR" | "STDIN_ERROR" | "EXIT_NONZERO" | "TIMEOUT";
type ReportHookFailure = (kind: string, code: HookFailure) => void;

function runHook(kind: string, payload: Record<string, unknown>, reportFailure?: ReportHookFailure): Promise<string> {
	return new Promise((resolve) => {
		let out = "";
		let done = false;
		let timer: ReturnType<typeof setTimeout> | undefined;
		const finish = (text: string, failure?: HookFailure) => {
			if (done) return;
			done = true;
			if (timer) clearTimeout(timer);
			if (failure) {
				// Только фиксированный код: stdout/stderr и payload могут содержать память.
				try { reportFailure?.(kind, failure); } catch { /* UI уже может закрываться. */ }
			}
			resolve(failure ? "" : text.trim());
		};
		try {
			const child = spawn(kind === "memory-gate" ? MEMORY_GATE_COMMAND : COMMAND, ["-hook", kind, "-agent", AGENT_NAME], {
				env: { ...process.env, PATH: `${join(homedir(), "go/bin")}:${process.env.PATH ?? ""}` },
				stdio: ["pipe", "pipe", "ignore"],
			});
			timer = setTimeout(() => {
				finish("", "TIMEOUT");
				child.kill();
			}, HOOK_TIMEOUT_MS);
			child.stdout.setEncoding("utf8");
			child.stdout.on("data", (chunk: string) => { if (!done) out += chunk; });
			child.on("error", () => finish("", "SPAWN_ERROR"));
			child.stdin.on("error", () => finish("", "STDIN_ERROR"));
			child.on("close", (code: number | null) => finish(code === 0 ? out : "", code === 0 ? undefined : "EXIT_NONZERO"));
			child.stdin.end(JSON.stringify(payload));
		} catch {
			finish("", "SPAWN_ERROR");
		}
	});
}

// Последний ответ агента из сообщений запуска
function lastAssistantText(messages: any[]): string {
	const last = [...(messages ?? [])].reverse().find((m) => m?.role === "assistant" && Array.isArray(m.content));
	return (last?.content ?? [])
		.filter((part: any) => part?.type === "text")
		.map((part: any) => part.text)
		.join("\n")
		.trim();
}

// На первом запуске Pi 1.5.2 выдаёт startup и для -c/--resume.
// Смотрим только типы непустых реплик: прошлый текст не отправляется заново.
// Текст из ответа MCP: берём текстовые части, остальное описываем
function resultText(result: any): string {
	const parts = Array.isArray(result?.content) ? result.content : [];
	const text = parts
		.map((part: any) => (part?.type === "text" ? part.text : `[${part?.type ?? "данные"}]`))
		.join("\n");
	return text || JSON.stringify(result ?? null);
}

export default function semaExtension(pi: ExtensionAPI) {
	let client: McpClient | null = null;
	const registered = new Set<string>();
	let memory = "";
	let memoryModel = "";
	let cwd = process.cwd();
	let pendingNotes: Promise<void> = Promise.resolve();
	let reportHookFailure: ReportHookFailure = () => undefined;
	const queueNote = (payload: Record<string, unknown>): void => {
		// Payload фиксирует cwd до возможной смены сессии. Ошибка одного
		// вызова не отменяет следующие; shutdown дождётся всей очереди.
		pendingNotes = pendingNotes.then(async () => {
			await runHook("note", payload, reportHookFailure);
		}).catch(() => reportHookFailure("note", "SPAWN_ERROR"));
	};

	pi.on("session_start", async (_event, ctx) => {
		cwd = ctx?.cwd || process.cwd();
		reportHookFailure = (kind, code) => {
			try { ctx.ui?.notify?.(`Память Сёмы: ${kind} не завершён (${code})`, "warning"); } catch { /* UI закрыт. */ }
		};
		client = new McpClient();
		try {
			await client.start(cwd);
			const { tools } = await client.listTools();
			for (const tool of tools ?? []) {
				const name = `sema_${tool.name}`.replace(/[^a-zA-Z0-9_]/g, "_");
				if (registered.has(name)) continue;
				registered.add(name);
				pi.registerTool({
					name,
					label: `Сема: ${tool.name}`,
					description: tool.description || `Инструмент Семы ${tool.name}`,
					// Схема параметров приходит от Семы как есть (JSON Schema)
					parameters: Type.Unsafe(tool.inputSchema ?? { type: "object", properties: {} }),
					async execute(_toolCallId, params, _signal, _onUpdate, toolCtx) {
						if (!client) throw new Error("Сема не подключена");
						const args = { ...(params ?? {}) };
						// Политика «наружу» проверяет фактическую модель, не догадку LLM.
						// Пустой id намеренно остаётся fail-closed; provider/Trusted не подменяются.
						if (Object.prototype.hasOwnProperty.call((tool.inputSchema as any)?.properties ?? {}, "model")) {
							args.model = toolCtx?.model?.id || "";
						}
						const result = await client.callTool(tool.name, args);
						return {
							content: [{ type: "text", text: resultText(result) }],
							details: { tool: tool.name, isError: !!result?.isError },
						};
					},
				});
			}
			ctx.ui?.notify?.(`Сема подключена: инструментов ${registered.size}`, "info");
		} catch (error) {
			ctx.ui?.notify?.("Сема не подключилась (MCP_INIT_FAILED)", "warning");
			client?.stop();
			client = null;
		}
	});

	const unavailable = "Память Сёмы недоступна. Проверьте агента, назначение папки и области на экране «Память → Области и доступ».";
	async function checkMemory(ctx: any, diagnostic: boolean): Promise<boolean> {
		const actualModel = ctx?.model?.id || "";
		const raw = await runHook("memory-gate", { cwd: ctx?.cwd || cwd, model: actualModel }, reportHookFailure);
		let result: any;
		try { result = JSON.parse(raw); } catch { /* Нет подтверждения доступа. */ }
		const allowed = result?.version === 1 && result.allowed === true &&
			typeof result.context === "string" && result.context.trim().length > 0;
		if (diagnostic || !allowed) {
			const message = allowed ? "Память Сёмы доступна." :
				(result?.version === 1 && typeof result.reason === "string" && result.reason || unavailable);
			if (ctx?.hasUI) ctx.ui.notify(message, allowed ? "info" : "warning");
			else process.stderr.write(message + "\n");
		}
		if (!diagnostic) {
			memoryModel = allowed ? actualModel : "";
			memory = allowed ? result.context : "";
		}
		return allowed;
	}
	pi.registerCommand("sema-memory", {
		description: "Локально проверить доступ к памяти Сёмы",
		handler: async (_args, ctx) => { await checkMemory(ctx, true); },
	});
	pi.on("input", async (event, ctx) => {
		const diagnostic = event.text.trim() === "sema: память";
		const allowed = await checkMemory(ctx, diagnostic);
		return { action: allowed && !diagnostic ? "continue" : "handled" };
	});
	pi.on("before_agent_start", async (event, ctx) => {
		if (!memory || ctx.model?.id !== memoryModel) return;
		return { systemPrompt: `${event.systemPrompt}\n\n${memory}` };
	});

	// Ответ агента — в сводку сессии
	pi.on("agent_end", async (event: any) => {
		const text = lastAssistantText(event?.messages);
		if (text) queueNote({ cwd, last_assistant_message: text });
	});

	pi.on("session_shutdown", async (event: any) => {
		try {
			// Не закрываем память раньше незавершённых note. /reload должен
			// лишь обновить контекст; quit/new/resume/fork завершают старую сессию.
			await pendingNotes;
			if (event?.reason !== "reload") await runHook("session-end", { cwd }, reportHookFailure);
		} finally {
			client?.stop();
			client = null;
		}
	});
}
