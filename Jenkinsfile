def isScheduledBuildAtUtcHour(int hour) {
    def timerCauses = currentBuild.getBuildCauses('hudson.triggers.TimerTrigger$TimerTriggerCause')
    if (timerCauses.isEmpty()) {
        return false
    }

    // timeInMillis is the scheduled timestamp; startTimeInMillis shifts when
    // an executor is queued and can misclassify the 3am and 4am jobs.
    long buildHour = (currentBuild.timeInMillis / 3600000L) as long
    return buildHour % 24L == hour
}

pipeline {
    agent none

    options {
        disableConcurrentBuilds(abortPrevious: true)
    }

    triggers {
        // Devel build at 3am, image rebuild at 4am, and database checks at 5am UTC.
        cron('TZ=UTC\n0 3 * * *\n0 4 * * *\n0 5 * * *')
    }

    environment {
        PROJECT_NAME = 'vidveil'
        PROJECT_ORG = 'apimgr'
        // Frozen on-disk identity (AI.md PART 2-4) - drives the registry image
        // name; distinct from PROJECT_NAME (the compiled binary's actual filename)
        INTERNAL_NAME = 'vidveil'
        // Project temporary paths are initialized in Setup and shared across stages.

        // Active provider: GitHub. To point this pipeline at Gitea, Forgejo,
        // GitLab, or Docker Hub instead, set GIT_FQDN to that provider's host
        // (omit for Docker Hub), GIT_TOKEN_CREDENTIAL_ID to a secret-text
        // credential ID for that provider, and REGISTRY to
        // "{provider_registry_host}/${PROJECT_ORG}/${INTERNAL_NAME}"
        // (Docker Hub REGISTRY is "docker.io/${PROJECT_ORG}/${INTERNAL_NAME}")
        // Optional third-party publishing reads DOCKER_USERNAME, DOCKER_REGISTRY,
        // and DOCKER_ORG from the Jenkins environment and binds the Secret text
        // credential with ID DOCKER_TOKEN to the DOCKER_TOKEN variable.
        GIT_FQDN = 'github.com'
        GIT_TOKEN_CREDENTIAL_ID = 'github-token'
        REGISTRY = "ghcr.io/${PROJECT_ORG}/${INTERNAL_NAME}"
        DOCS_URL = 'https://vidveil.readthedocs.io/'
    }

    stages {
        stage('Setup') {
            agent { label 'amd64' }
            steps {
                script {
                    if ((env.TAG_NAME ?: '') ==~ /^(\d{14}|[vV]?\d+\.\d+\.\d+)-beta$/) {
                        env.BUILD_TYPE = 'beta'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.TAG_NAME) {
                        if (!(env.TAG_NAME ==~ /^[vV]?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)$/)) {
                            error('Stable release tags must use MAJOR.MINOR.PATCH with an optional leading v or V and no leading zeroes.')
                        }
                        env.BUILD_TYPE = 'release'
                        env.VERSION = env.TAG_NAME.replaceFirst('^[vV]', '')
                    } else if (env.BRANCH_NAME == 'main') {
                        // Devel identity is the commit being built, not a timestamp
                        env.BUILD_TYPE = 'devel'
                        env.VERSION = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    } else {
                        env.BUILD_TYPE = 'dev'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-dev'
                    }
                    env.COMMIT_ID = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    env.BUILD_EPOCH = sh(script: 'date -u +%s', returnStdout: true).trim()
                    env.BUILD_DATE = sh(script: "date -u -d @${env.BUILD_EPOCH} +\"%Y-%m-%dT%H:%M:%SZ\"", returnStdout: true).trim()
                    def siteOutput = sh(script: 'if [ -f site.txt ]; then head -n 1 site.txt; else printf "%s" "${OFFICIAL_SITE:-}"; fi', returnStdout: true)
                    def officialSite = siteOutput.replaceFirst(/[\r\n]+$/, '')
                    if (officialSite && !(officialSite ==~ /^https?:\/\/[A-Za-z0-9._~:\/?#@!&()*+,;=%-]+$/)) {
                        error('OFFICIAL_SITE must be an http(s) URL containing only URL characters.')
                    }
                    env.OFFICIAL_SITE = officialSite
                    env.LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                    env.HAS_CLI = sh(script: '[ -d src/client ] && echo true || echo false', returnStdout: true).trim()
                    env.PROJECT_TMP_DIR = sh(script: 'printf "%s" "${TMPDIR:-$HOME/.local/tmp}/${PROJECT_ORG}/${INTERNAL_NAME}"', returnStdout: true).trim()
                    env.GO_CACHE = "${env.PROJECT_TMP_DIR}/go/mod"
                    env.GO_BUILD = "${env.PROJECT_TMP_DIR}/go/build"
                    env.BINDIR = "${env.PROJECT_TMP_DIR}/go/bin"
                    env.RELDIR = "${env.PROJECT_TMP_DIR}/go/release"
                    env.RUN_DIR = sh(script: 'mkdir -p "${PROJECT_TMP_DIR}/go/mod" "${PROJECT_TMP_DIR}/go/build" "${PROJECT_TMP_DIR}/go/bin" "${PROJECT_TMP_DIR}/go/release" "${PROJECT_TMP_DIR}/runs" && mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX"', returnStdout: true).trim()
                }
                sh 'mkdir -p ${BINDIR} ${RELDIR}'
                echo "Build type: ${BUILD_TYPE}, Version: ${VERSION}"
            }
        }

        stage('Generate API specifications') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-specgen-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        --user "$(id -u):$(id -g)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        -e CGO_ENABLED=0 \
                        casjaysdev/go:latest \
                        sh -c 'go run ./src/specgen --check --output-dir "$RUN_DIR/generated-api"'
                '''
            }
        }

        stage('Build Server') {
            when {
                // The 4am timer exists only to refresh the devel image.
                expression { !isScheduledBuildAtUtcHour(4) }
            }
            parallel {
                stage('Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-amd64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-linux-amd64" binaries/${PROJECT_NAME}-linux-amd64'

                                stash name: "artifact-${PROJECT_NAME}-linux-amd64", includes: "binaries/${PROJECT_NAME}-linux-amd64"
                    }
                }
                stage('Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-linux-arm64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-linux-arm64" binaries/${PROJECT_NAME}-linux-arm64'

                                stash name: "artifact-${PROJECT_NAME}-linux-arm64", includes: "binaries/${PROJECT_NAME}-linux-arm64"
                    }
                }
                stage('Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-amd64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-darwin-amd64" binaries/${PROJECT_NAME}-darwin-amd64'

                                stash name: "artifact-${PROJECT_NAME}-darwin-amd64", includes: "binaries/${PROJECT_NAME}-darwin-amd64"
                    }
                }
                stage('Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-darwin-arm64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-darwin-arm64" binaries/${PROJECT_NAME}-darwin-arm64'

                                stash name: "artifact-${PROJECT_NAME}-darwin-arm64", includes: "binaries/${PROJECT_NAME}-darwin-arm64"
                    }
                }
                stage('Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-amd64.exe ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-windows-amd64.exe" binaries/${PROJECT_NAME}-windows-amd64.exe'

                                stash name: "artifact-${PROJECT_NAME}-windows-amd64.exe", includes: "binaries/${PROJECT_NAME}-windows-amd64.exe"
                    }
                }
                stage('Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-windows-arm64.exe ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-windows-arm64.exe" binaries/${PROJECT_NAME}-windows-arm64.exe'

                                stash name: "artifact-${PROJECT_NAME}-windows-arm64.exe", includes: "binaries/${PROJECT_NAME}-windows-arm64.exe"
                    }
                }
                stage('FreeBSD AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-amd64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-freebsd-amd64" binaries/${PROJECT_NAME}-freebsd-amd64'

                                stash name: "artifact-${PROJECT_NAME}-freebsd-amd64", includes: "binaries/${PROJECT_NAME}-freebsd-amd64"
                    }
                }
                stage('FreeBSD ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-freebsd-arm64 ./src
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-freebsd-arm64" binaries/${PROJECT_NAME}-freebsd-arm64'

                                stash name: "artifact-${PROJECT_NAME}-freebsd-arm64", includes: "binaries/${PROJECT_NAME}-freebsd-arm64"
                    }
                }
            }
        }

        stage('Build CLI') {
            when {
                allOf {
                    expression { env.HAS_CLI == 'true' }
                    expression { !isScheduledBuildAtUtcHour(4) }
                }
            }
            parallel {
                stage('CLI Linux AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-amd64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-linux-amd64" binaries/${PROJECT_NAME}-cli-linux-amd64'

                                stash name: "artifact-${PROJECT_NAME}-cli-linux-amd64", includes: "binaries/${PROJECT_NAME}-cli-linux-amd64"
                    }
                }
                stage('CLI Linux ARM64') {
                    agent { label 'arm64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-arm64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-linux-arm64" binaries/${PROJECT_NAME}-cli-linux-arm64'

                                stash name: "artifact-${PROJECT_NAME}-cli-linux-arm64", includes: "binaries/${PROJECT_NAME}-cli-linux-arm64"
                    }
                }
                stage('CLI Darwin AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-amd64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-darwin-amd64" binaries/${PROJECT_NAME}-cli-darwin-amd64'

                                stash name: "artifact-${PROJECT_NAME}-cli-darwin-amd64", includes: "binaries/${PROJECT_NAME}-cli-darwin-amd64"
                    }
                }
                stage('CLI Darwin ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-arm64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-darwin-arm64" binaries/${PROJECT_NAME}-cli-darwin-arm64'

                                stash name: "artifact-${PROJECT_NAME}-cli-darwin-arm64", includes: "binaries/${PROJECT_NAME}-cli-darwin-arm64"
                    }
                }
                stage('CLI Windows AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-amd64.exe ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-windows-amd64.exe" binaries/${PROJECT_NAME}-cli-windows-amd64.exe'

                                stash name: "artifact-${PROJECT_NAME}-cli-windows-amd64.exe", includes: "binaries/${PROJECT_NAME}-cli-windows-amd64.exe"
                    }
                }
                stage('CLI Windows ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-arm64.exe ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-windows-arm64.exe" binaries/${PROJECT_NAME}-cli-windows-arm64.exe'

                                stash name: "artifact-${PROJECT_NAME}-cli-windows-arm64.exe", includes: "binaries/${PROJECT_NAME}-cli-windows-arm64.exe"
                    }
                }
                stage('CLI FreeBSD AMD64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-amd64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-freebsd-amd64" binaries/${PROJECT_NAME}-cli-freebsd-amd64'

                                stash name: "artifact-${PROJECT_NAME}-cli-freebsd-amd64", includes: "binaries/${PROJECT_NAME}-cli-freebsd-amd64"
                    }
                }
                stage('CLI FreeBSD ARM64') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-cli-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -ldflags "${LDFLAGS}" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-arm64 ./src/client
                        '''

                                sh 'mkdir -p binaries && cp "${BINDIR}/${PROJECT_NAME}-cli-freebsd-arm64" binaries/${PROJECT_NAME}-cli-freebsd-arm64'

                                stash name: "artifact-${PROJECT_NAME}-cli-freebsd-arm64", includes: "binaries/${PROJECT_NAME}-cli-freebsd-arm64"
                    }
                }
            }
        }

        // Build optional GUI artifacts separately from the default static CLI.
        stage('Build GUI client') {
            when {
                allOf {
                    expression { fileExists('src/client/gui') }
                    expression { !isScheduledBuildAtUtcHour(4) }
                }
            }
            agent { label 'amd64' }
            steps {
                script {
                    def targets = [
                        [os: 'linux', arch: 'amd64', ext: ''],
                        [os: 'linux', arch: 'arm64', ext: ''],
                        [os: 'darwin', arch: 'amd64', ext: ''],
                        [os: 'darwin', arch: 'arm64', ext: ''],
                        [os: 'windows', arch: 'amd64', ext: '.exe'],
                        [os: 'windows', arch: 'arm64', ext: '.exe']
                    ]
                    targets.each { target ->
                        def binary = "${PROJECT_NAME}-cli-gui-${target.os}-${target.arch}${target.ext}"
                        sh """
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-gui-${target.os}-${target.arch}-\$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -w /app \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e CGO_ENABLED=0 \
                                -e GOOS=${target.os} \
                                -e GOARCH=${target.arch} \
                                casjaysdev/go:latest \
                                go build -buildvcs=false -trimpath -tags gui -ldflags "${LDFLAGS}" -o ${BINDIR}/${binary} ./src/client
                        """
                        sh "mkdir -p binaries && cp \"${BINDIR}/${binary}\" binaries/${binary}"
                        stash name: "artifact-${binary}", includes: "binaries/${binary}"
                    }
                }
            }
        }

        stage('Lint') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-lint-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e CGO_ENABLED=0 \
                        casjaysdev/go:latest \
                        sh -c 'go vet ./... && staticcheck ./... && if ls tests/*.sh >/dev/null 2>&1; then shellcheck tests/*.sh && shfmt -d -i 2 -ci tests/*.sh; fi'
                '''
            }
        }

        stage('Test') {
            agent { label 'amd64' }
            steps {
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${RUN_DIR}:${RUN_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -e RUN_DIR=${RUN_DIR} \
                                -e TMPDIR=${RUN_DIR} \
                        -w /app \
                        casjaysdev/go:latest \
                        sh -c 'mkdir -p "$RUN_DIR/coverage/data" && TMPDIR="$RUN_DIR" go test -v -cover ./... -args -test.gocoverdir="$RUN_DIR/coverage/data" && go tool covdata textfmt -i="$RUN_DIR/coverage/data" -o="$RUN_DIR/coverage/coverage.out" && PCT=$(go tool cover -func="$RUN_DIR/coverage/coverage.out" | awk "/^total:/ {gsub(\"%\",\"\",\$3); print int(\$3)}") && [ "$PCT" -ge 60 ] || { echo "coverage $PCT% < 60%"; exit 1; }'
                '''
            }
        }

        stage('Database compatibility') {
            when {
                expression { isScheduledBuildAtUtcHour(5) }
            }
            agent { label 'amd64' }
            steps {
                sh 'bash tests/database_compatibility.sh'
            }
        }

        // Security gates mirror the required CI provider jobs.
        stage('Security') {
            parallel {
                stage('Secret scan') {
                    agent { label 'amd64' }
                    steps {
                        script {
                            // New branches, schedules, and manually started
                            // jobs scan history; changes to an existing branch
                            // scan the latest commit range.
                            def timerBuild = !currentBuild.getBuildCauses('hudson.triggers.TimerTrigger$TimerTriggerCause').isEmpty()
                            def manualBuild = !currentBuild.getBuildCauses('hudson.model.Cause$UserIdCause').isEmpty()
                            def previousCommit = env.GIT_PREVIOUS_COMMIT
                            def newBranchBuild = !env.CHANGE_ID && (!previousCommit || previousCommit ==~ /0+/)
                            def fullHistory = timerBuild || manualBuild || newBranchBuild
                            def scanArgs
                            if (fullHistory) {
                                scanArgs = 'git file://. --results=verified'
                            } else if (env.CHANGE_ID && env.CHANGE_TARGET) {
                                sh "git fetch --no-tags origin '${env.CHANGE_TARGET}'"
                                def mergeBase = sh(script: "git merge-base 'origin/${env.CHANGE_TARGET}' HEAD", returnStdout: true).trim()
                                scanArgs = "git file://. --since-commit ${mergeBase} --results=verified,unknown"
                            } else {
                                scanArgs = 'git file://. --since-commit HEAD~1 --results=verified,unknown'
                            }
                            sh """
                            docker run --rm --no-healthcheck \
                                --name "${PROJECT_NAME}-trufflehog-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v '${env.WORKSPACE}:/repo' \
                                -w /repo \
                                docker.io/trufflesecurity/trufflehog@sha256:59b244249d1a1aef4baa24fe73d3c931616264482580d806d77f6c74d26b3e42 \
                                ${scanArgs} --exclude-paths=.github/trufflehog-exclude.txt --fail
                            """
                        }
                    }
                }
                stage('Workflow policy') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            bad=$(grep -RnE '^[[:space:]]*(-[[:space:]]*)?uses:|^[[:space:]]*-[[:space:]]*\{[^}]*uses:' .github/ .gitea/ .forgejo/ 2>/dev/null | grep -vE 'uses:[[:space:]]*\./|uses:[[:space:]]*[^[:space:]]+@[0-9a-f]{40}([[:space:],}]|$)' || true)
                            if [ -n "$bad" ]; then echo "unpinned actions found:"; echo "$bad"; exit 1; fi
                            bad=$(awk '
                                function check(s, r) {
                                    if (match(s, /([A-Za-z0-9.-]+\.[A-Za-z0-9.-]+\/[A-Za-z0-9._:@/-]+|casjaysdev\/[A-Za-z0-9._:@/-]+)/)) {
                                        r = substr(s, RSTART, RLENGTH)
                                        if (r != "casjaysdev/go:latest" && r !~ /@sha256:[0-9a-f]+$/ && r !~ "^local/") print FNR ": " r
                                    }
                                }
                                /docker run/ { command = $0; active = 1; if ($0 !~ /\\[[:space:]]*$/) { check(command); active = 0 }; next }
                                active { command = command " " $0; if ($0 !~ /\\[[:space:]]*$/) { check(command); active = 0 } }
                                /docker\.image\(/ || /agent.*docker/ || /image[[:space:]]+[\042\047]/ { check($0) }
                            ' Jenkinsfile)
                            if [ -n "$bad" ]; then echo "unpinned Jenkins images found:"; echo "$bad"; exit 1; fi
                        '''
                    }
                }
                stage('Check licenses') {
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-licenses-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -w /app \
                                casjaysdev/go:latest \
                                bash scripts/verify-licenses.sh
                        '''
                    }
                }
                stage('Vulnerability scan') {
                    when { expression { fileExists('go.sum') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker run --rm --no-healthcheck \
                                --user "$(id -u):$(id -g)" \
                                --name "${PROJECT_NAME}-vuln-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                casjaysdev/go:latest \
                                govulncheck ./...
                        '''
                    }
                }
                stage('Image scan') {
                    when { expression { fileExists('docker/Dockerfile') } }
                    agent { label 'amd64' }
                    steps {
                        sh '''
                            docker build --pull --no-cache -t local/scan-target:ci -f docker/Dockerfile .
                            docker run --rm --no-healthcheck \
                                --name "${PROJECT_NAME}-trivy-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v /var/run/docker.sock:/var/run/docker.sock \
                                docker.io/aquasec/trivy@sha256:152250a00485c128eacf57a3ecb4b0402440bf8d19dceeb2302dc5e95a26adab \
                                image --exit-code 1 --severity CRITICAL,HIGH local/scan-target:ci
                        '''
                    }
                    post {
                        always {
                            sh 'docker rmi local/scan-target:ci || true'
                        }
                    }
                }
            }
        }

        stage('Release: Stable') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'release' }
            }
            steps {
                script {
                    if (fileExists('src/client/gui')) {
                        unstash 'artifact-vidveil-cli-gui-linux-amd64'
                        unstash 'artifact-vidveil-cli-gui-linux-arm64'
                        unstash 'artifact-vidveil-cli-gui-darwin-amd64'
                        unstash 'artifact-vidveil-cli-gui-darwin-arm64'
                        unstash 'artifact-vidveil-cli-gui-windows-amd64.exe'
                        unstash 'artifact-vidveil-cli-gui-windows-arm64.exe'
                    }
                }
                unstash 'artifact-vidveil-linux-amd64'
                unstash 'artifact-vidveil-linux-arm64'
                unstash 'artifact-vidveil-darwin-amd64'
                unstash 'artifact-vidveil-darwin-arm64'
                unstash 'artifact-vidveil-windows-amd64.exe'
                unstash 'artifact-vidveil-windows-arm64.exe'
                unstash 'artifact-vidveil-freebsd-amd64'
                unstash 'artifact-vidveil-freebsd-arm64'
                unstash 'artifact-vidveil-cli-linux-amd64'
                unstash 'artifact-vidveil-cli-linux-arm64'
                unstash 'artifact-vidveil-cli-darwin-amd64'
                unstash 'artifact-vidveil-cli-darwin-arm64'
                unstash 'artifact-vidveil-cli-windows-amd64.exe'
                unstash 'artifact-vidveil-cli-windows-arm64.exe'
                unstash 'artifact-vidveil-cli-freebsd-amd64'
                unstash 'artifact-vidveil-cli-freebsd-arm64'
                sh 'echo "${VERSION}" > ${RELDIR}/version.txt'
                sh '''
                    for f in binaries/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh 'tar -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz --exclude=.git --exclude=.github --exclude=.gitea --exclude=.forgejo --exclude=binaries --exclude=releases --exclude=*.tar.gz .'
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -w /app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls -1 | LC_ALL=C sort | grep -Ev '^(sha256|sha512)[.]txt$')"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p binaries && cp -a ${RELDIR}/. binaries/'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        stage('Release: Beta') {
            agent { label 'amd64' }
            when {
                expression { env.BUILD_TYPE == 'beta' }
            }
            steps {
                script {
                    if (fileExists('src/client/gui')) {
                        unstash 'artifact-vidveil-cli-gui-linux-amd64'
                        unstash 'artifact-vidveil-cli-gui-linux-arm64'
                        unstash 'artifact-vidveil-cli-gui-darwin-amd64'
                        unstash 'artifact-vidveil-cli-gui-darwin-arm64'
                        unstash 'artifact-vidveil-cli-gui-windows-amd64.exe'
                        unstash 'artifact-vidveil-cli-gui-windows-arm64.exe'
                    }
                }
                unstash 'artifact-vidveil-linux-amd64'
                unstash 'artifact-vidveil-linux-arm64'
                unstash 'artifact-vidveil-darwin-amd64'
                unstash 'artifact-vidveil-darwin-arm64'
                unstash 'artifact-vidveil-windows-amd64.exe'
                unstash 'artifact-vidveil-windows-arm64.exe'
                unstash 'artifact-vidveil-freebsd-amd64'
                unstash 'artifact-vidveil-freebsd-arm64'
                unstash 'artifact-vidveil-cli-linux-amd64'
                unstash 'artifact-vidveil-cli-linux-arm64'
                unstash 'artifact-vidveil-cli-darwin-amd64'
                unstash 'artifact-vidveil-cli-darwin-arm64'
                unstash 'artifact-vidveil-cli-windows-amd64.exe'
                unstash 'artifact-vidveil-cli-windows-arm64.exe'
                unstash 'artifact-vidveil-cli-freebsd-amd64'
                unstash 'artifact-vidveil-cli-freebsd-arm64'
                sh 'echo "${VERSION}" > ${RELDIR}/version.txt'
                sh '''
                    for f in binaries/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh 'tar -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz --exclude=.git --exclude=.github --exclude=.gitea --exclude=.forgejo --exclude=binaries --exclude=releases --exclude=*.tar.gz .'
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -w /app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls -1 | LC_ALL=C sort | grep -Ev '^(sha256|sha512)[.]txt$')"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p binaries && cp -a ${RELDIR}/. binaries/'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        stage('Release: Devel') {
            agent { label 'amd64' }
            when {
                beforeAgent true
                allOf {
                    expression { env.BUILD_TYPE == 'devel' }
                    expression { !isScheduledBuildAtUtcHour(4) }
                }
            }
            steps {
                script {
                    if (fileExists('src/client/gui')) {
                        unstash 'artifact-vidveil-cli-gui-linux-amd64'
                        unstash 'artifact-vidveil-cli-gui-linux-arm64'
                        unstash 'artifact-vidveil-cli-gui-darwin-amd64'
                        unstash 'artifact-vidveil-cli-gui-darwin-arm64'
                        unstash 'artifact-vidveil-cli-gui-windows-amd64.exe'
                        unstash 'artifact-vidveil-cli-gui-windows-arm64.exe'
                    }
                }
                unstash 'artifact-vidveil-linux-amd64'
                unstash 'artifact-vidveil-linux-arm64'
                unstash 'artifact-vidveil-darwin-amd64'
                unstash 'artifact-vidveil-darwin-arm64'
                unstash 'artifact-vidveil-windows-amd64.exe'
                unstash 'artifact-vidveil-windows-arm64.exe'
                unstash 'artifact-vidveil-freebsd-amd64'
                unstash 'artifact-vidveil-freebsd-arm64'
                unstash 'artifact-vidveil-cli-linux-amd64'
                unstash 'artifact-vidveil-cli-linux-arm64'
                unstash 'artifact-vidveil-cli-darwin-amd64'
                unstash 'artifact-vidveil-cli-darwin-arm64'
                unstash 'artifact-vidveil-cli-windows-amd64.exe'
                unstash 'artifact-vidveil-cli-windows-arm64.exe'
                unstash 'artifact-vidveil-cli-freebsd-amd64'
                unstash 'artifact-vidveil-cli-freebsd-arm64'
                sh 'echo "${VERSION}" > ${RELDIR}/version.txt'
                sh '''
                    for f in binaries/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done
                '''
                sh 'tar -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz --exclude=.git --exclude=.github --exclude=.gitea --exclude=.forgejo --exclude=binaries --exclude=releases --exclude=*.tar.gz .'
                sh '''
                    docker run --rm --no-healthcheck \
                        --user "$(id -u):$(id -g)" \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -w /app \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(ls -1 | LC_ALL=C sort | grep -Ev '^(sha256|sha512)[.]txt$')"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p binaries && cp -a ${RELDIR}/. binaries/'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        stage('Docker') {
            agent { label 'amd64' }
            when {
                beforeAgent true
                anyOf {
                    branch 'main'
                    buildingTag()
                }
                expression { !isScheduledBuildAtUtcHour(3) && !isScheduledBuildAtUtcHour(4) }
            }
            steps {
                script {
                    def tags = "-t ${REGISTRY}:${COMMIT_ID}"

                    if (env.BUILD_TYPE == 'release') {
                        def yymm = new Date().format('yyMM')
                        tags += " -t ${REGISTRY}:${VERSION}"
                        tags += " -t ${REGISTRY}:latest"
                        tags += " -t ${REGISTRY}:${yymm}"
                    } else if (env.BUILD_TYPE == 'beta') {
                        tags += " -t ${REGISTRY}:beta"
                    }

                    withCredentials([string(credentialsId: GIT_TOKEN_CREDENTIAL_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "maintainer=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.schema-version=${VERSION}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - standard image (alpine)" \
                            --label "org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --label "org.opencontainers.image.version=${VERSION}" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:maintainer=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - standard image (alpine)" \
                            --annotation "manifest:org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            ${tags} \
                            --push \
                            .
                        ./tests/check-image.sh "${REGISTRY}:${COMMIT_ID}"
                    """

                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                set -eu
                                DOCKER_CONFIG="\$RUN_DIR/docker-config-standard"
                                mkdir -p "\$DOCKER_CONFIG"
                                export DOCKER_CONFIG
                                trap 'docker logout "\${DOCKER_REGISTRY:-docker.io}" >/dev/null 2>&1 || true; rm -r -- "\$DOCKER_CONFIG"' EXIT
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                for ref in ${tags}; do
                                    [ "\$ref" = -t ] && continue
                                    docker buildx imagetools create -t "\$DEST:\${ref##*:}" "\$ref"
                                done
                            """
                        }
                    }
                }
            }
        }

        stage('Docker: Devel') {
            agent { label 'amd64' }
            when {
                beforeAgent true
                branch 'main'
            }
            steps {
                script {
                    withCredentials([string(credentialsId: GIT_TOKEN_CREDENTIAL_ID, variable: 'GIT_TOKEN')]) {
                        sh """
                            echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                        """
                    }

                    sh """
                        docker buildx create --name multiarch-builder --use 2>/dev/null || docker buildx use multiarch-builder
                        docker buildx build \
                            -f docker/Dockerfile.dev \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "maintainer=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.schema-version=${VERSION}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - development image (alpine, debug mode)" \
                            --label "org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --label "org.opencontainers.image.version=${VERSION}" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:maintainer=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - development image (alpine, debug mode)" \
                            --annotation "manifest:org.opencontainers.image.licenses=GPL-3.0-or-later" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            -t ${REGISTRY}:devel \
                            --push \
                            .
                        ./tests/check-image.sh "${REGISTRY}:devel"
                    """

                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                set -eu
                                DOCKER_CONFIG="\$RUN_DIR/docker-config-devel"
                                mkdir -p "\$DOCKER_CONFIG"
                                export DOCKER_CONFIG
                                trap 'docker logout "\${DOCKER_REGISTRY:-docker.io}" >/dev/null 2>&1 || true; rm -r -- "\$DOCKER_CONFIG"' EXIT
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                docker buildx imagetools create -t "\$DEST:devel" "${REGISTRY}:devel"
                            """
                        }
                    }
                }
            }
        }

    }

    post {
        always {
            sh 'bash tests/cleanup-ci-run.sh'
            cleanWs()
        }
    }
}
