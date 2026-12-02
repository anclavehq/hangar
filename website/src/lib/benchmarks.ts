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
	date: "2026-12-02",
	hangarVersion: "main at a65859c",
	host: "Intel N97 (4 cores) with 16 GB of memory, Debian 13, SATA SSD, Docker 29.9",
	limits: "each server capped at 2 CPUs and 2 GiB of memory, pinned to cores 0-1",
	client: "MinIO warp 1.3.1 pinned to cores 2-3, 5 rounds of 5 s per workload, each server alone, median reported",
	command: "tools/bench/run.sh",
} as const;

export const workloads: readonly Workload[] = [
	{
		name: "PUT 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 15.9, p50: 6.7, p99: 25.0 },
			rustfs: { value: 4.7, p50: 24.2, p99: 50.2 },
			minio: { value: 4.9, p50: 20.0, p99: 101.3 },
		},
	},
	{
		name: "GET 4 KiB",
		unit: "MiB/s",
		concurrency: 32,
		results: {
			hangar: { value: 46.9, p50: 2.2, p99: 9.4 },
			rustfs: { value: 22.9, p50: 5.2, p99: 13.8 },
			minio: { value: 17.9, p50: 6.1, p99: 21.1 },
		},
	},
	{
		name: "PUT 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 436.7, p50: 36.1, p99: 72.2 },
			rustfs: { value: 213.4, p50: 77.3, p99: 134.8 },
			minio: { value: 176.7, p50: 86.0, p99: 195.9 },
		},
	},
	{
		name: "GET 1 MiB",
		unit: "MiB/s",
		concurrency: 16,
		results: {
			hangar: { value: 1978.6, p50: 7.7, p99: 19.3 },
			rustfs: { value: 602.5, p50: 26.0, p99: 49.3 },
			minio: { value: 1005.3, p50: 15.1, p99: 40.8 },
		},
	},
	{
		name: "PUT 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 568.6, p50: 475.2, p99: 745.2 },
			rustfs: { value: 194.6, p50: 1315.3, p99: 1348.7 },
			minio: { value: 274.6, p50: 972.8, p99: 1092.3 },
		},
	},
	{
		name: "GET 64 MiB",
		unit: "MiB/s",
		concurrency: 4,
		results: {
			hangar: { value: 2406.6, p50: 104.4, p99: 154.2 },
			rustfs: { value: 702.6, p50: 369.2, p99: 586.5 },
			minio: { value: 774.4, p50: 385.3, p99: 564.1 },
		},
	},
	{
		name: "LIST 10,000 keys",
		unit: "ops/s",
		concurrency: 8,
		results: {
			hangar: { value: 107987, p50: 90.0, p99: 123.0 },
			rustfs: { value: 40763, p50: 243.8, p99: 311.1 },
			minio: { value: 32162, p50: 453.7, p99: 535.5 },
		},
	},
];

export const footprint: readonly FootprintRow[] = [
	{ name: "Disk used for 1 GiB with 75% duplicates", unit: "MiB", values: { hangar: 257, rustfs: 1028, minio: 1026 } },
	{ name: "Idle memory (RSS)", unit: "MiB", values: { hangar: 10.7, rustfs: 23.2, minio: 70.3 } },
	{ name: "Peak memory, PUT 1 MiB", unit: "MiB", values: { hangar: 89.0, rustfs: 180.0, minio: 384.0 } },
	{ name: "Peak memory, GET 1 MiB", unit: "MiB", values: { hangar: 84.0, rustfs: 187.0, minio: 717.0 } },
	{ name: "Peak memory, PUT 64 MiB", unit: "MiB", values: { hangar: 117.0, rustfs: 196.0, minio: 1054.0 } },
	{ name: "Peak memory, GET 64 MiB", unit: "MiB", values: { hangar: 128.0, rustfs: 621.0, minio: 935.0 } },
	{ name: "Container image", unit: "MB", values: { hangar: 40.7, rustfs: 501.0, minio: 161.8 } },
	{ name: "Startup to first response", unit: "s", values: { hangar: 0.14, rustfs: 0.17, minio: 0.36 } },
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
		headline: "2.2×",
		caption: "less memory than RustFS, 8.5× less than MinIO",
		unit: "MiB",
		lowerIsBetter: true,
		values: { hangar: 84, rustfs: 187, minio: 717 },
	},
	{
		label: "PUT throughput · 4 KiB objects, 32 clients",
		headline: "3.2×",
		caption: "MinIO, 3.4× RustFS",
		unit: "MiB/s",
		lowerIsBetter: false,
		values: { hangar: 15.9, rustfs: 4.7, minio: 4.9 },
	},
];
