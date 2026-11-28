<?php
/**
 * Exports the calendars and address books of a Nextcloud installation for
 * `talanor import-nextcloud`. Nextcloud does not need to be running: the
 * script reads the database through Nextcloud's own configuration, so it
 * works with MySQL/MariaDB, PostgreSQL and SQLite alike.
 *
 * Run it like occ, as the web server user:
 *
 *   sudo -u www-data php nextcloud-dav-export.php /var/www/nextcloud > nextcloud-dav.json
 *   sudo -u www-data php nextcloud-dav-export.php /var/www/nextcloud alice bob > nextcloud-dav.json
 *
 * Everything needed for a transparent switch is exported: collection and
 * object names (URIs), ETags and the sync change log, so devices keep syncing
 * without re-downloading or deleting anything. Deleted items (trash bin),
 * subscriptions and calendars shared by other users are not exported.
 */

if (PHP_SAPI !== 'cli') {
	exit(1);
}
if ($argc < 2 || !is_file(rtrim($argv[1], '/') . '/lib/base.php')) {
	fwrite(STDERR, "usage: php {$argv[0]} <nextcloud directory> [user ...] > nextcloud-dav.json\n");
	exit(2);
}
ini_set('memory_limit', '-1');
// Older Nextcloud versions on a newer PHP print deprecation notices while
// loading. On stdout they would end up in the export, and Nextcloud refuses
// to start when a notice is printed while it reads config.php ("Config file
// has leading content"). Keep stdout for the JSON only.
error_reporting(E_ALL & ~E_DEPRECATED & ~E_USER_DEPRECATED);
ini_set('display_errors', 'stderr');
$dir = realpath($argv[1]);
$onlyUsers = array_slice($argv, 2);

// Check the database driver first: without it Nextcloud fails deep inside its
// bootstrap with just "could not find driver".
$CONFIG = [];
$configFile = (getenv('NEXTCLOUD_CONFIG_DIR') ?: $dir . '/config/') . '/config.php';
if (is_readable($configFile)) {
	ob_start();
	include $configFile;
	ob_end_clean();
} else {
	fwrite(STDERR, "Cannot read $configFile (run the script as the user that owns Nextcloud, e.g. sudo -u www-data).\n");
	exit(1);
}
$dbtype = $CONFIG['dbtype'] ?? 'sqlite';
$drivers = ['mysql' => ['pdo_mysql', 'mysql'], 'pgsql' => ['pdo_pgsql', 'pgsql'], 'sqlite' => ['pdo_sqlite', 'sqlite3'], 'sqlite3' => ['pdo_sqlite', 'sqlite3']];
$phpver = PHP_MAJOR_VERSION . '.' . PHP_MINOR_VERSION;
if (isset($drivers[$dbtype]) && !extension_loaded($drivers[$dbtype][0])) {
	[$ext, $pkg] = $drivers[$dbtype];
	fwrite(STDERR, "Nextcloud uses a '$dbtype' database, but this PHP ($phpver, " . PHP_BINARY . ") has no $ext extension.\n" .
		"Either install it, on Debian / Raspberry Pi OS:  sudo apt install php$phpver-$pkg\n" .
		"or run this script with the PHP version Nextcloud ran with (see: ls /usr/bin/php*), e.g.  sudo -u www-data php8.2 " . $argv[0] . " …\n");
	exit(1);
}

// The export needs no caching. The configured caches often don't work from
// the command line (APCu is off there unless apc.enable_cli=1) or need a
// server that is no longer running (Redis, Memcached), so use Nextcloud's
// in-process cache instead. NC_<key> variables override config.php values.
foreach (['memcache.local', 'memcache.distributed', 'memcache.locking'] as $key) {
	if (!empty($CONFIG[$key]) && getenv('NC_' . $key) === false) {
		putenv('NC_' . $key . '=\\OC\\Memcache\\ArrayCache');
	}
}

chdir($dir);
ob_start();
try {
	require_once $dir . '/lib/base.php';
	$db = class_exists('\OCP\Server') ? \OCP\Server::get(\OCP\IDBConnection::class) : \OC::$server->getDatabaseConnection();
} catch (\Throwable $e) {
	ob_end_clean();
	fwrite(STDERR, "Nextcloud could not be loaded: " . $e->getMessage() . "\n");
	if ($dbtype === 'mysql' || $dbtype === 'pgsql') {
		fwrite(STDERR, "The $dbtype database server must be running (dbhost in config.php: " . ($CONFIG['dbhost'] ?? 'localhost') . ").\n");
	}
	exit(1);
}
$stray = ob_get_clean();
if (trim((string)$stray) !== '') {
	fwrite(STDERR, $stray);
}

function rows($db, string $table): array {
	$qb = $db->getQueryBuilder();
	$qb->select('*')->from($table);
	$res = method_exists($qb, 'executeQuery') ? $qb->executeQuery() : $qb->execute();
	$out = [];
	while ($row = $res->fetch()) {
		foreach ($row as $k => $v) {
			if (is_resource($v)) { // PostgreSQL returns blobs as streams
				$row[$k] = stream_get_contents($v);
			}
		}
		$out[] = $row;
	}
	$res->closeCursor();
	return $out;
}

function userOf(string $principal): ?string {
	$prefix = 'principals/users/';
	return strncmp($principal, $prefix, strlen($prefix)) === 0 ? substr($principal, strlen($prefix)) : null;
}

$users = [];
$stats = ['calendars' => 0, 'events' => 0, 'addressbooks' => 0, 'contacts' => 0];

// One pass per table keeps this fast on large installations.
$sets = [
	'calendars' => ['calendars', 'calendarobjects', 'calendarchanges', 'calendarid', 'calendardata'],
	'addressbooks' => ['addressbooks', 'cards', 'addressbookchanges', 'addressbookid', 'carddata'],
];
foreach ($sets as $key => [$colTable, $objTable, $chgTable, $fk, $dataCol]) {
	$cols = [];
	foreach (rows($db, $colTable) as $c) {
		$user = userOf((string)$c['principaluri']);
		if ($user === null || ($onlyUsers && !in_array($user, $onlyUsers, true)) || !empty($c['deleted_at'])) {
			continue;
		}
		$cols[(int)$c['id']] = [
			'user' => $user,
			'uri' => (string)$c['uri'],
			'displayname' => (string)($c['displayname'] ?? ''),
			'description' => (string)($c['description'] ?? ''),
			'color' => (string)($c['calendarcolor'] ?? ''),
			'order' => (int)($c['calendarorder'] ?? 0),
			'timezone' => (string)($c['timezone'] ?? ''),
			'components' => (string)($c['components'] ?? ''),
			'synctoken' => (int)$c['synctoken'],
			'objects' => [],
			'changes' => [],
		];
	}
	foreach (rows($db, $objTable) as $o) {
		$id = (int)$o[$fk];
		// calendartype 1 = subscription objects
		if (!isset($cols[$id]) || !empty($o['deleted_at']) || (int)($o['calendartype'] ?? 0) !== 0) {
			continue;
		}
		$cols[$id]['objects'][] = [
			'uri' => (string)$o['uri'],
			'data' => base64_encode((string)$o[$dataCol]),
			'etag' => (string)($o['etag'] ?? ''),
			'lastmodified' => (int)($o['lastmodified'] ?? 0),
		];
	}
	foreach (rows($db, $chgTable) as $ch) {
		$id = (int)$ch[$fk];
		if (!isset($cols[$id]) || (int)($ch['calendartype'] ?? 0) !== 0) {
			continue;
		}
		$cols[$id]['changes'][] = [
			'uri' => (string)$ch['uri'],
			'synctoken' => (int)$ch['synctoken'],
			'operation' => (int)$ch['operation'],
		];
	}
	foreach ($cols as $c) {
		$user = $c['user'];
		unset($c['user']);
		$users[$user][$key][] = $c;
		$stats[$key]++;
		$stats[$key === 'calendars' ? 'events' : 'contacts'] += count($c['objects']);
	}
}

echo json_encode(['format' => 'talanor-nextcloud-dav-1', 'exported' => date('c'), 'users' => $users],
	JSON_UNESCAPED_SLASHES | JSON_INVALID_UTF8_SUBSTITUTE | JSON_THROW_ON_ERROR), "\n";
fwrite(STDERR, sprintf("Exported %d user(s): %d calendar(s) with %d object(s), %d address book(s) with %d contact(s).\n",
	count($users), $stats['calendars'], $stats['events'], $stats['addressbooks'], $stats['contacts']));
