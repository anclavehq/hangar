export const quickstartCommands: readonly string[] = [
	"mkdir hangar-data && printf '[s3]\\nenabled = true\\n' > hangar-data/config.toml && sudo chown -R 10001:10001 hangar-data",
	'docker run -d --name hangar -p 9000:9000 -e HANGAR_ADMIN_TOKEN="$(openssl rand -hex 32)" -v "$PWD/hangar-data:/data" ghcr.io/sowahq/hangar:latest',
	"docker exec hangar hangar s3keys create -p read -p write",
	"aws --endpoint-url http://127.0.0.1:9000 s3 cp ./photo.jpg s3://photos/",
];
