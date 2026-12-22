package catalog

import "github.com/boracomet/gocker/internal/core"

// Image tags name the major version only: small updates arrive with a new deployment, while a new major
// version would not start with the old data.
var databases = []Template{
	{
		ID: "postgresql", Name: "PostgreSQL", Category: categoryDatabase, Icon: "database", MemoryMB: 512,
		Description: core.T(
			"A database that keeps the data of your apps in tables. A good first choice when an app needs a database and you are not sure which one.",
			"Uygulamalarınızın verilerini tablolarda saklayan bir veritabanı. Bir uygulama veritabanı istiyor ve hangisini seçeceğinizi bilmiyorsanız iyi bir başlangıçtır."),
		Fields: []Field{databaseName("app"), databaseUser("app"), databasePassword()},
		Image:  "postgres:18-alpine", Port: 5432,
		Env:        []core.EnvVar{plain("POSTGRES_DB", "{{database}}"), plain("POSTGRES_USER", "{{user}}"), secret("POSTGRES_PASSWORD", "{{password}}")},
		Volumes:    []core.Volume{volume("data", "/var/lib/postgresql")}, // since version 18; before it was …/data
		Connection: connect("5432", "{{env:POSTGRES_DB}}", "{{env:POSTGRES_USER}}", "{{env:POSTGRES_PASSWORD}}", "postgresql://{{env:POSTGRES_USER}}:{{env:POSTGRES_PASSWORD}}@{{slug}}:5432/{{env:POSTGRES_DB}}"),
	},
	{
		ID: "mysql", Name: "MySQL", Category: categoryDatabase, Icon: "database", MemoryMB: 1024,
		Description: core.T(
			"The database many websites use, WordPress for example. Choose it when an app asks for MySQL.",
			"Birçok web sitesinin, örneğin WordPress'in kullandığı veritabanı. Bir uygulama MySQL istiyorsa bunu seçin."),
		Fields: []Field{databaseName("app"), sqlUser(), databasePassword(), rootPassword()},
		Image:  "mysql:8.4", Port: 3306,
		Env: []core.EnvVar{
			plain("MYSQL_DATABASE", "{{database}}"), plain("MYSQL_USER", "{{user}}"),
			secret("MYSQL_PASSWORD", "{{password}}"), secret("MYSQL_ROOT_PASSWORD", "{{rootPassword}}"),
		},
		Volumes:    []core.Volume{volume("data", "/var/lib/mysql")},
		Connection: append(connect("3306", "{{env:MYSQL_DATABASE}}", "{{env:MYSQL_USER}}", "{{env:MYSQL_PASSWORD}}", "mysql://{{env:MYSQL_USER}}:{{env:MYSQL_PASSWORD}}@{{slug}}:3306/{{env:MYSQL_DATABASE}}"), hidden(core.T("Administrator password (root)", "Yönetici şifresi (root)"), "{{env:MYSQL_ROOT_PASSWORD}}")),
	},
	{
		ID: "mariadb", Name: "MariaDB", Category: categoryDatabase, Icon: "database", MemoryMB: 512,
		Description: core.T(
			"Works like MySQL but needs less memory. A good choice for WordPress on a small server.",
			"MySQL gibi çalışır ama daha az bellek ister. Küçük bir sunucuda WordPress için iyi bir seçimdir."),
		Fields: []Field{databaseName("app"), sqlUser(), databasePassword(), rootPassword()},
		Image:  "mariadb:11.8", Port: 3306,
		Env: []core.EnvVar{
			plain("MARIADB_DATABASE", "{{database}}"), plain("MARIADB_USER", "{{user}}"),
			secret("MARIADB_PASSWORD", "{{password}}"), secret("MARIADB_ROOT_PASSWORD", "{{rootPassword}}"),
		},
		Volumes:    []core.Volume{volume("data", "/var/lib/mysql")},
		Connection: append(connect("3306", "{{env:MARIADB_DATABASE}}", "{{env:MARIADB_USER}}", "{{env:MARIADB_PASSWORD}}", "mysql://{{env:MARIADB_USER}}:{{env:MARIADB_PASSWORD}}@{{slug}}:3306/{{env:MARIADB_DATABASE}}"), hidden(core.T("Administrator password (root)", "Yönetici şifresi (root)"), "{{env:MARIADB_ROOT_PASSWORD}}")),
	},
	{
		ID: "valkey", Name: "Valkey (Redis)", Category: categoryDatabase, Icon: "database", MemoryMB: 256,
		Description: core.T(
			"A very fast store for short-lived data such as sign-ins, queues and caches. It is the free successor of Redis: apps that ask for Redis work with it.",
			"Oturumlar, kuyruklar ve önbellek gibi kısa ömürlü veriler için çok hızlı bir depo. Redis'in özgür devamıdır: Redis isteyen uygulamalar onunla çalışır."),
		Fields: []Field{databasePassword()},
		Image:  "valkey/valkey:8.1-alpine", Port: 6379,
		// The password goes in through a file, because everybody on the machine can read command lines. The
		// image's own start script then gives up its root rights.
		// Valkey does not know the container's memory limit. Without one of its own the system would end it when
		// it grows, again after every start; with one it refuses new data and keeps running. 70 % leaves room for
		// saving. The second file is the older way Linux tells the limit; "max" or no file means no limit.
		Command: `umask 077; { printf 'requirepass "%s"\nappendonly yes\n' "$VALKEY_PASSWORD"; ` +
			`m=$(cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory/memory.limit_in_bytes 2>/dev/null | head -n 1); ` +
			`case $m in ''|*[!0-9]*) ;; *) echo "maxmemory $((m / 10 * 7))";; esac; } > /tmp/start.conf; exec docker-entrypoint.sh valkey-server - < /tmp/start.conf`,
		Env:        []core.EnvVar{secret("VALKEY_PASSWORD", "{{password}}")},
		Volumes:    []core.Volume{volume("data", "/data")},
		Connection: connect("6379", "", "", "{{env:VALKEY_PASSWORD}}", "redis://:{{env:VALKEY_PASSWORD}}@{{slug}}:6379"),
	},
	{
		ID: "mongodb", Name: "MongoDB", Category: categoryDatabase, Icon: "database", MemoryMB: 1024,
		Description: core.T(
			"A database that stores documents instead of tables. Choose it when an app asks for MongoDB. Very old or very cheap servers may lack a processor feature it needs, and a Raspberry Pi 4 or older always does; it then does not start.",
			"Tablolar yerine belge saklayan bir veritabanı. Bir uygulama MongoDB istiyorsa bunu seçin. Çok eski ya da çok ucuz sunucularda ihtiyaç duyduğu işlemci özelliği bulunmayabilir, Raspberry Pi 4 ve daha eskilerinde ise hiç yoktur; o zaman başlamaz."),
		Fields: []Field{databaseUser("root"), databasePassword()},
		Image:  "mongo:8.0", Port: 27017,
		Env:        []core.EnvVar{plain("MONGO_INITDB_ROOT_USERNAME", "{{user}}"), secret("MONGO_INITDB_ROOT_PASSWORD", "{{password}}")},
		Volumes:    []core.Volume{volume("data", "/data/db"), volume("config", "/data/configdb")},
		Connection: connect("27017", "", "{{env:MONGO_INITDB_ROOT_USERNAME}}", "{{env:MONGO_INITDB_ROOT_PASSWORD}}", "mongodb://{{env:MONGO_INITDB_ROOT_USERNAME}}:{{env:MONGO_INITDB_ROOT_PASSWORD}}@{{slug}}:27017/?authSource=admin"),
	},
}
