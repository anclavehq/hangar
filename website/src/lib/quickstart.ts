export const quickstartCommands: readonly string[] = [
	"docker run -d --name hangar -p 127.0.0.1:8080:8080 -p 9000:9000 -v hangar-data:/data ghcr.io/sowahq/hangar:latest",
	"docker exec hangar hangar s3keys create -p read -p write",
	"aws --endpoint-url http://127.0.0.1:9000 s3 mb s3://photos",
	"aws --endpoint-url http://127.0.0.1:9000 s3 cp ./photo.jpg s3://photos/",
];
