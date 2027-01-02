<?php
// PHP truth: which repository file declares each class or function a file names.
//
//   php bench/truth/php.php <php-parser checkout> <repo-root> <out.edges>
//
// Uses nikic/php-parser and its NameResolver, which applies PHP's own rules:
// PHP fixes the full name of a class when it compiles a file, so no code runs.
// A name two files declare gets an edge to each of them in <out.edges>.any and
// none in <out.edges>.
use PhpParser\{Node, NodeTraverser, NodeVisitorAbstract, ParserFactory};
use PhpParser\NodeVisitor\NameResolver;

ini_set('memory_limit', '-1');
[, $lib, $root, $out] = $argv;
spl_autoload_register(fn ($c) => str_starts_with($c, 'PhpParser\\') ? require "$lib/lib/" . strtr($c, '\\', '/') . '.php' : null);
$parser = (new ParserFactory())->createForNewestSupportedVersion();
$files = array_filter(explode("\0", shell_exec('git -C ' . escapeshellarg($root) . ' ls-files -z "*.php"')), fn ($f) => $f !== '' && is_file("$root/$f"));
$declared = ['class' => [], 'function' => []];
$named = [];

class Visitor extends NodeVisitorAbstract {
    public array $declares = ['class' => [], 'function' => []];
    public array $names = ['class' => [], 'function' => []];
    public function enterNode(Node $n) {
        if ($n instanceof Node\Stmt\ClassLike && $n->namespacedName) $this->declares['class'][strtolower($n->namespacedName)] = 1;
        if ($n instanceof Node\Stmt\Function_) $this->declares['function'][strtolower($n->namespacedName)] = 1;
        if ($n instanceof Node\Stmt\Use_ || $n instanceof Node\Stmt\GroupUse) {
            foreach ($n->uses as $use) {
                $kind = $use->type | $n->type;
                $name = strtolower(($n instanceof Node\Stmt\GroupUse ? $n->prefix . '\\' : '') . $use->name);
                if ($kind === Node\Stmt\Use_::TYPE_NORMAL) $this->names['class'][$name] = 1;
                if ($kind === Node\Stmt\Use_::TYPE_FUNCTION) $this->names['function'][$name] = 1;
            }
            return NodeTraverser::DONT_TRAVERSE_CHILDREN;
        }
        if ($n instanceof Node\Expr\FuncCall && $n->name instanceof Node\Name) {
            $spaced = $n->name->getAttribute('namespacedName');
            $this->names['function'][strtolower($n->name) . '|' . strtolower($spaced ?? $n->name)] = 1;
        } elseif ($n instanceof Node\Name\FullyQualified) {
            $this->names['class'][strtolower($n)] = 1;
        }
    }
}

foreach ($files as $file) {
    $visitor = new Visitor();
    try {
        $tree = $parser->parse(file_get_contents("$root/$file"));
        $walker = new NodeTraverser(new NameResolver(), $visitor);
        $walker->traverse($tree);
    } catch (PhpParser\Error $e) {
        continue;
    }
    foreach ($visitor->declares as $kind => $names) foreach ($names as $name => $_) $declared[$kind][$name][] = $file;
    $named[$file] = $visitor->names;
}
$one = $any = [];
foreach ($named as $file => $kinds) {
    foreach ($kinds as $kind => $names) {
        foreach ($names as $name => $_) {
            [$global, $spaced] = array_pad(explode('|', $name), 2, $name);
            $at = $declared[$kind][$spaced] ?? $declared[$kind][$global] ?? [];
            foreach ($at as $to) {
                if ($to === $file) continue;
                $any["$file\t$to"] = 1;
                if (count($at) === 1) $one["$file\t$to"] = 1;
            }
        }
    }
}
ksort($one); ksort($any);
file_put_contents($out, implode("\n", array_keys($one)) . "\n");
file_put_contents("$out.any", implode("\n", array_keys($any)) . "\n");
file_put_contents("$out.files", implode("\n", array_keys($named)) . "\n");
fprintf(STDERR, "%d files, %d edges, %d with names declared twice\n", count($named), count($one), count($any));
