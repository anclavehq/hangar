export type Target = "hangar" | "rustfs" | "minio";

export const targets: readonly Target[] = ["hangar", "rustfs", "minio"];

export const targetLabels: Record<Target, string> = {
	hangar: "Hangar",
	rustfs: "RustFS 1.0.7",
	minio: "MinIO 2025-10-15",
};

export interface Throughput {
	value: number;
	p50: number;
	p99: number;
}

export interface Workload {
	name: string;
	unit: "MiB/s" | "ops/s";
	concurrency: number;
	results: Record<Target, Throughput>;
}

export interface FootprintRow {
	name: string;
	unit: string;
	values: Record<Target, number>;
}

export const run = {
	date: "2026-11-30",
	hangarVersion: "main at 85c6dd8",
	host: "Apple M4, 24 GB, Colima VM (6 vCPU, 8 GiB), Docker 29.5",
	limits: "each server capped at 2 CPUs and 2 GiB of memory",
	client: "MinIO warp 1.8.2 on the host, 2 rounds of 5 s per workload, each server alone, median reported",
	command: "tools/bench/run.sh",
} as const;

export const workloads: readonly Workload[] = [
	{
		name: "PUT 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 44.5, p50: 2.5, p99: 7.6 },
			rustfs: { value: 12.8, p50: 9.3, p99: 21.6 },
			minio: { value: 17.3, p50: 6.2, p99: 30.8 },
		},
	},
	{
		name: "GET 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 70.5, p50: 1.6, p99: 4.0 },
			rustfs: { value: 74.1, p50: 1.6, p99: 3.4 },
			minio: { value: 43.5, p50: 1.8, p99: 38.9 },
		},
	},
	{
		name: "PUT 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 209.3, p50: 76.3, p99: 109.5 },
			rustfs: { value: 196.9, p50: 80.5, p99: 130.1 },
			minio: { value: 197.9, p50: 80.3, p99: 133.8 },
		},
	},
	{
		name: "GET 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 357.5, p50: 42.0, p99: 74.4 },
			rustfs: { value: 351.7, p50: 45.2, p99: 68.2 },
			minio: { value: 363.7, p50: 43.3, p99: 63.2 },
		},
	},
	{
		name: "PUT 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 216.1, p50: 1200.4, p99: 1291.9 },
			rustfs: { value: 200.6, p50: 1367.1, p99: 1442.5 },
			minio: { value: 209.1, p50: 1295.7, p99: 1433.0 },
		},
	},
	{
		name: "GET 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 359.5, p50: 738.0, p99: 832.0 },
			rustfs: { value: 325.1, p50: 782.2, p99: 836.5 },
			minio: { value: 334.5, p50: 758.1, p99: 871.0 },
		},
	},
	{
		name: "LIST 10,000 keys",
		unit: "ops/s",
		concurrency: 8,
		results: {
			hangar: { value: 375359, p50: 24.4, p99: 42.2 },
			rustfs: { value: 85577, p50: 109.8, p99: 172.9 },
			minio: { value: 93049, p50: 94.5, p99: 380.5 },
		},
	},
];

export const footprint: readonly FootprintRow[] = [
	{ name: "Disk used for 1 GiB with 75% duplicates", unit: "MiB", values: { hangar: 257, rustfs: 1028, minio: 1026 } },
	{ name: "Idle memory (RSS)", unit: "MiB", values: { hangar: 5, rustfs: 17, minio: 56 } },
	{ name: "Peak memory, PUT 1 MiB", unit: "MiB", values: { hangar: 108, rustfs: 212, minio: 450 } },
	{ name: "Peak memory, GET 1 MiB", unit: "MiB", values: { hangar: 123, rustfs: 221, minio: 591 } },
	{ name: "Peak memory, PUT 64 MiB", unit: "MiB", values: { hangar: 160, rustfs: 242, minio: 676 } },
	{ name: "Peak memory, GET 64 MiB", unit: "MiB", values: { hangar: 294, rustfs: 606, minio: 728 } },
	{ name: "Container image", unit: "MB", values: { hangar: 10.1, rustfs: 132.7, minio: 40.8 } },
	{ name: "Startup to first response", unit: "s", values: { hangar: 0.03, rustfs: 0.03, minio: 0.3 } },
];

export interface Highlight {
	label: string;
	headline: string;
	caption: string;
	unit: string;
	lowerIsBetter: boolean;
	values: Record<Target, number>;
}

export const highlights: readonly Highlight[] = [
	{
		label: "Disk used · 1 GiB uploaded, 256 MiB unique",
		headline: "4×",
		caption: "less disk than RustFS and MinIO",
		unit: "MiB",
		lowerIsBetter: true,
		values: { hangar: 257, rustfs: 1028, minio: 1026 },
	},
	{
		label: "Peak memory · GET 1 MiB, 16 clients",
		headline: "1.8×",
		caption: "less memory than RustFS, 4.8× less than MinIO",
		unit: "MiB",
		lowerIsBetter: true,
		values: { hangar: 123, rustfs: 221, minio: 591 },
	},
	{
		label: "PUT throughput · 4 KiB objects, 32 clients",
		headline: "2.6×",
		caption: "MinIO, 3.5× RustFS",
		unit: "MiB/s",
		lowerIsBetter: false,
		values: { hangar: 44.5, rustfs: 12.8, minio: 17.3 },
	},
];
