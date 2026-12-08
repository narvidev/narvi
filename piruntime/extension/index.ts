// Narvi's pi extension (technical plan §45.3). pi loads it only because
// Narvi passes it by path (`-e`), never by discovery. It is empty until
// the runtime adapter fills it, and it registers no command: pi runs an
// extension's command for any prompt that starts with `/<name>`.
export default function (_pi: unknown): void {}
