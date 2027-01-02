// Java truth: which repository file declares each name javac resolves.
//
//   java bench/truth/JavaRefs.java <repo-root> <out.edges>
//
// Every .java file of the repository goes through javac's own attribution, with
// annotation processors off and nothing built or run. Third-party jars are not
// on the class path, so a call whose receiver type comes from one stays
// unresolved and is left out: the edges are a lower bound on members, and exact
// for types the repository declares and a file names.
//
// Writes src<TAB>dst lines to <out.edges> (imports, named types and members),
// <out.edges>.named (imports and named types only) and <out.edges>.files.
import com.sun.source.tree.*;
import com.sun.source.util.*;
import java.nio.file.*;
import java.util.*;
import java.util.stream.*;
import javax.lang.model.element.*;
import javax.tools.*;

public class JavaRefs {
    static Path root;

    static String rel(CompilationUnitTree unit) {
        return root.relativize(Path.of(unit.getSourceFile().toUri())).toString();
    }

    public static void main(String[] args) throws Exception {
        root = Path.of(args[0]).toRealPath();
        Process git = new ProcessBuilder("git", "-C", root.toString(), "ls-files", "-z", "*.java").start();
        List<Path> files = Arrays.stream(new String(git.getInputStream().readAllBytes()).split("\0"))
            .filter(f -> !f.isEmpty() && !f.endsWith("module-info.java") && Files.isRegularFile(root.resolve(f)))
            .map(root::resolve).toList();
        JavaCompiler compiler = ToolProvider.getSystemJavaCompiler();
        StandardJavaFileManager manager = compiler.getStandardFileManager(d -> {}, null, null);
        JavacTask task = (JavacTask) compiler.getTask(null, manager, d -> {}, List.of("-proc:none", "-Xmaxerrs", "1",
            "-XDshould-stop.ifError=FLOW", "-classpath", "/nonexistent", "-sourcepath", "/nonexistent"), null, manager.getJavaFileObjectsFromPaths(files));
        Trees trees = Trees.instance(task);
        List<CompilationUnitTree> units = new ArrayList<>();
        task.parse().forEach(units::add);
        try { task.analyze(); } catch (Throwable t) { System.err.println("analyze: " + t); }
        Set<String> named = new TreeSet<>(), all = new TreeSet<>(), sources = new TreeSet<>();
        for (CompilationUnitTree unit : units) {
            String from = rel(unit);
            sources.add(from);
            new TreePathScanner<Void, Void>() {
                void use() {
                    Element e;
                    try { e = trees.getElement(getCurrentPath()); } catch (RuntimeException x) { return; }
                    if (e == null || e.getKind() == ElementKind.PACKAGE) return;
                    boolean type = e.getKind().isClass() || e.getKind().isInterface();
                    while (e != null && !(e instanceof TypeElement t && t.getNestingKind() == NestingKind.TOP_LEVEL)) e = e.getEnclosingElement();
                    if (e == null) return;
                    TreePath path = trees.getPath(e);
                    if (path == null) return;
                    String to = rel(path.getCompilationUnit());
                    if (to.equals(from)) return;
                    all.add(from + "\t" + to);
                    if (type) named.add(from + "\t" + to);
                }
                @Override public Void visitIdentifier(IdentifierTree t, Void v) { use(); return super.visitIdentifier(t, v); }
                @Override public Void visitMemberSelect(MemberSelectTree t, Void v) { use(); return super.visitMemberSelect(t, v); }
                @Override public Void visitMemberReference(MemberReferenceTree t, Void v) { use(); return super.visitMemberReference(t, v); }
                @Override public Void visitPackage(PackageTree t, Void v) { return scan(t.getAnnotations(), v); }
            }.scan(unit, null);
        }
        Files.write(Path.of(args[1]), all);
        Files.write(Path.of(args[1] + ".named"), named);
        Files.write(Path.of(args[1] + ".files"), sources);
        System.err.println(sources.size() + " files, " + all.size() + " edges, " + named.size() + " by a named type");
    }
}
