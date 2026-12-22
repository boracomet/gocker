package build

import (
	"regexp"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const maxModules = 200 // of one Java project that are looked at

var (
	javaPom       = regexp.MustCompile(`<(?:java\.version|maven\.compiler\.release|maven\.compiler\.target|release)>\s*(?:1\.)?(\d{1,2})\s*<`)
	javaGradle    = regexp.MustCompile(`(?:source|target)Compatibility\s*=?\s*(?:JavaVersion\.VERSION_)?['"]?(?:1[._])?(\d{1,2})`)
	javaToolchain = regexp.MustCompile(`(?:JavaLanguageVersion\.of|jvmToolchain)\(\s*['"]?(\d{1,2})`)

	mavenModule   = regexp.MustCompile(`<module>\s*([^<\s]+)\s*</module>`)
	gradleInclude = regexp.MustCompile(`\binclude\b\s*\(?((?:\s*['"][^'"\n]+['"]\s*,?)+)`)
	quoted        = regexp.MustCompile(`['"]([^'"\n]+)['"]`)

	// What the build file of a module says when its jar can be started. A library may name the group
	// org.springframework.boot too, but not as a plugin.
	mavenProgram = regexp.MustCompile(`<artifactId>\s*spring-boot-maven-plugin\s*<|<mainClass>`)
	gradleBoot   = regexp.MustCompile(`['"]org\.springframework\.boot['"]|(?i:\bplugins\.spring\.?boot\b)`)
	javaQuarkus  = regexp.MustCompile(`<groupId>\s*(?:io\.quarkus|\$\{quarkus\.platform\.group-id\})|['"]io\.quarkus['"]`)
	gradleFatJar = regexp.MustCompile(`['"](?:com\.gradleup\.shadow|com\.github\.johnrengelman\.shadow)['"]|Main-Class`)
)

// extraJDKs are versions that exist as an image but are not one of those javaVersion returns.
var extraJDKs = []string{"8", "11", "16", "18", "19", "20", "22", "23", "24"}

func detectJava(s source) (Plan, bool) {
	file := s.first("pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts")
	if file == "" {
		return Plan{}, false
	}
	maven := file == "pom.xml"
	text := s.read(file)
	modules := javaModules(s, maven)
	if strings.HasPrefix(file, "settings.") && len(modules) == 0 {
		return Plan{}, false
	}
	p := Plan{Lang: "java", Port: 8080, RunCmd: "java -Dserver.port=$PORT -jar app.jar"}
	p.recipe.setup = []string{addUser}

	// module is the folder of the program, "" = the project itself.
	module, boot := "", strings.Contains(text, "org.springframework.boot")
	if len(modules) > 0 {
		var others []string
		if module, others = javaProgram(s, maven, modules); module == "" {
			p.RunCmd = ""
			p.Notes = append(p.Notes, core.T(
				"This project has several modules, and we could not tell which one is the program. Enter the start command, for example java -Dserver.port=$PORT -jar web/target/web-1.0.jar.",
				"Bu projede birden fazla modül var ve hangisinin program olduğunu anlayamadık. Başlatma komutunu yazın, örneğin java -Dserver.port=$PORT -jar web/target/web-1.0.jar."))
		} else {
			moduleText := javaBuildFile(s, maven, module)
			boot = gradleBoot.MatchString(moduleText)
			text += "\n" + moduleText
		}
		if len(others) > 0 {
			p.Notes = append(p.Notes, severalNote(module, others))
		}
	}
	jars, cmd := "target", "mvn -B -DskipTests package"
	if maven {
		v := javaVersion(match(javaPom, text))
		p.Label = "Java (Maven)"
		p.recipe.base, p.recipe.image = "maven:3-eclipse-temurin-"+v, "eclipse-temurin:"+v+"-jre"
		if len(modules) == 0 && !strings.Contains(text, "<modules>") {
			p.recipe.manifests = []string{"pom.xml"}
			p.recipe.install = []string{"mvn -B -q dependency:go-offline || true"} // only fills the cache
		}
	} else {
		exact := match(javaToolchain, text)
		v := javaVersion(exact)
		if exact == "" {
			v = javaVersion(match(javaGradle, text))
		} else if slices.Contains(extraJDKs, exact) {
			// Gradle insists on exactly this version for the code, but cannot always run on it itself.
			p.recipe.jdk = "eclipse-temurin:" + exact + "-jdk"
		}
		p.Label, jars = "Java (Gradle)", "build/libs"
		task := "assemble"
		if boot && p.RunCmd != "" {
			task = "bootJar"
		}
		if module != "" { // builds this module and what it needs, not the others
			task = ":" + strings.ReplaceAll(module, "/", ":") + ":" + task
		}
		cmd = "gradle --no-daemon " + task
		p.recipe.base, p.recipe.image = "gradle:9-jdk"+v, "eclipse-temurin:"+v+"-jre"
		if s.isFile("gradlew") && s.isFile("gradle/wrapper/gradle-wrapper.jar") { // the project chose its Gradle version
			cmd = "sh ./gradlew --no-daemon " + task
			p.recipe.base = "eclipse-temurin:" + v + "-jdk"
		}
		gradleCache(s, strings.TrimSuffix(cmd, task), &p.recipe)
	}
	if javaQuarkus.MatchString(text) {
		build, start := cmd, "java -Dquarkus.http.port=$PORT -jar "+strings.SplitN(jars, "/", 2)[0]+"/quarkus-app/quarkus-run.jar"
		p.Notes = append(p.Notes, core.Text{
			EN: "Gocker cannot start Quarkus projects by itself yet. Enter " + build + " as the build command and " + start + " as the start command.",
			TR: "Gocker, Quarkus projelerini henüz kendiliğinden başlatamıyor. Derleme komutu olarak " + build + ", başlatma komutu olarak " + start + " yazın."})
	}
	pick, winPick := "", ""
	if p.RunCmd != "" {
		rest := append([]string{"src", strings.SplitN(jars, "/", 2)[0], ".gradle"}, modules...)
		p.recipe.finish = []string{"rm -rf " + strings.Join(rest, " ")}
		if module != "" {
			jars = module + "/" + jars
		}
		pick = ` && cp "$(ls ` + jars + `/*.jar | grep -v -e '-sources' -e '-javadoc' -e '-plain' -e '/original-' | head -n 1)" app.jar`
		winPick = ` && for %f in (` + strings.ReplaceAll(jars, "/", `\`) + `\*.jar) do @copy /Y "%f" app.jar >NUL`
	}
	p.BuildCmd = cmd + pick
	start := p.RunCmd != ""
	p.host = func(goos string) (string, string) {
		run := ""
		if start {
			run = "java -Dserver.address=127.0.0.1 -Dserver.port=" + portVar(goos) + " -jar app.jar"
		}
		if goos != "windows" {
			return cmd + pick, run
		}
		return strings.Replace(cmd, "sh ./gradlew", "gradlew.bat", 1) + winPick, run
	}
	return p, true
}

// gradleCache fetches Gradle and the packages before the source is copied, so that they are cached until a
// build file changes. It only fills the cache: when it fails, the build itself says why.
func gradleCache(s source, gradle string, r *recipe) {
	const every = `allprojects { tasks.register("gockerFetch") { doLast { configurations.findAll { it.canBeResolved }.each { c -> try { c.files } catch (Exception e) {} } } } }`
	r.manifests = s.existing("build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "gradle.properties", "gradlew")
	if s.isDir("gradle") {
		r.manifests = append(r.manifests, "gradle/")
	}
	// The usual folder is a volume in Gradle's own image, and older builders forget what is written there.
	r.baseEnv = append(r.baseEnv, "GRADLE_USER_HOME=/opt/gradle-home")
	r.install = []string{"printf '%s\\n' '" + every + "' > /tmp/fetch.gradle && " + gradle + "-q -I /tmp/fetch.gradle gockerFetch || true"}
}

// javaModules returns the folders of the modules, or nothing when the program is at the top.
func javaModules(s source, maven bool) []string {
	var names []string
	if maven {
		for _, m := range mavenModule.FindAllStringSubmatch(s.read("pom.xml"), maxModules) {
			names = append(names, m[1])
		}
	} else if !s.isDir("src/main") {
		settings := s.read(s.first("settings.gradle", "settings.gradle.kts"))
		for _, list := range gradleInclude.FindAllStringSubmatch(settings, maxModules) {
			for _, m := range quoted.FindAllStringSubmatch(list[1], maxModules) {
				names = append(names, strings.ReplaceAll(strings.TrimPrefix(m[1], ":"), ":", "/"))
			}
		}
	}
	var out []string
	for _, n := range names {
		if n = folder(n, ""); n != "" && len(out) < maxModules && !slices.Contains(out, n) && s.isDir(n) {
			out = append(out, n)
		}
	}
	return out
}

func javaBuildFile(s source, maven bool, dir string) string {
	if maven {
		return s.read(dir + "/pom.xml")
	}
	return s.read(s.first(dir+"/build.gradle", dir+"/build.gradle.kts"))
}

// javaProgram finds the module whose jar can be started. others are further ones.
func javaProgram(s source, maven bool, modules []string) (module string, others []string) {
	var found, fat []string
	for _, m := range modules {
		text := javaBuildFile(s, maven, m)
		switch {
		case maven && mavenProgram.MatchString(text), !maven && gradleBoot.MatchString(text):
			found = append(found, m)
		case !maven && gradleFatJar.MatchString(text):
			fat = append(fat, m)
		}
	}
	if found = append(found, fat...); len(found) == 0 {
		return "", nil
	}
	return found[0], found[1:]
}

// javaVersion picks a version with long-term support that can run code written for v.
func javaVersion(v string) string {
	switch n := toPort(v); {
	case n == 0:
		return "21"
	case n <= 17:
		return "17"
	case n <= 21:
		return "21"
	}
	return "25"
}
