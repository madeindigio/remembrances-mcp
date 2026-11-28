#!/bin/bash
# Script to cross-compile shared libraries for different platforms
# This script should be run inside the goreleaser-cross Docker container

set -e

PROJECT_ROOT="${PROJECT_ROOT:-/go/src/github.com/madeindigio/remembrances-mcp}"
LLAMA_CPP_DIR="${LLAMA_CPP_DIR:-$HOME/www/MCP/Remembrances/go-llama.cpp}"
SURREALDB_DIR="${SURREALDB_DIR:-/www/MCP/Remembrances/surrealdb-embedded}"
DIST_LIBS_DIR="${PROJECT_ROOT}/dist/libs"
TARGET_PLATFORM="${TARGET_PLATFORM:-}"
TARGET_ARCH="${TARGET_ARCH:-}"
BUILD_LLAMA_CPP="${BUILD_LLAMA_CPP:-1}"
BUILD_LLAMA_SHIM="${BUILD_LLAMA_SHIM:-1}"
# The surrealdb crate major this branch links. The Go side, the schema and the
# datastore format all follow it, so building the wrapper from a checkout of
# another major is refused rather than shipped.
EXPECTED_SURREALDB_MAJOR="${EXPECTED_SURREALDB_MAJOR:-4}"

# Colors for output
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
NC='\033[0m' # No Color

log_info() {
    echo -e "${GREEN}[INFO]${NC} $1"
}

log_warn() {
    echo -e "${YELLOW}[WARN]${NC} $1"
}

log_error() {
    echo -e "${RED}[ERROR]${NC} $1"
}

should_build_target() {
    local platform=$1
    local arch=$2

    if [ -n "${TARGET_PLATFORM}" ] && [ "${platform}" != "${TARGET_PLATFORM}" ]; then
        return 1
    fi

    if [ -n "${TARGET_ARCH}" ] && [ "${arch}" != "${TARGET_ARCH}" ]; then
        return 1
    fi

    return 0
}

# Function to build llama.cpp for a specific platform
build_llama_cpp() {
    local platform=$1
    local arch=$2
    local cc=$3
    local cxx=$4

    log_info "Building llama.cpp for ${platform}-${arch}..."

    local output_dir="${DIST_LIBS_DIR}/${platform}-${arch}"
    mkdir -p "${output_dir}"

    # Check if llama.cpp source exists
    if [ ! -d "${LLAMA_CPP_DIR}/llama.cpp" ]; then
        log_error "llama.cpp source not found at ${LLAMA_CPP_DIR}/llama.cpp"
        log_error "Please run: cd ${LLAMA_CPP_DIR} && git submodule update --init --recursive"
        return 1
    fi

    if command -v git >/dev/null 2>&1; then
        git -C "${LLAMA_CPP_DIR}/llama.cpp" config --global --add safe.directory "${LLAMA_CPP_DIR}/llama.cpp" || true
    fi

    # Create a build directory for this platform
    local build_dir="${LLAMA_CPP_DIR}/build-${platform}-${arch}"
    mkdir -p "${build_dir}"

    # Configure CMake for cross-compilation
    cd "${build_dir}"

    # Platform-specific CMake flags
    local cmake_flags="-DLLAMA_STATIC=OFF -DBUILD_SHARED_LIBS=ON -DLLAMA_CURL=OFF"
    local cmake_cflags="${CFLAGS}"
    local cmake_cxxflags="${CXXFLAGS}"

    case "${platform}" in
        darwin)
            cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_NAME=Darwin"
            if [ "${arch}" = "arm64" ]; then
                cmake_flags="${cmake_flags} -DCMAKE_OSX_ARCHITECTURES=arm64"
                cmake_flags="${cmake_flags} -DLLAMA_METAL=ON"
            else
                cmake_flags="${cmake_flags} -DCMAKE_OSX_ARCHITECTURES=x86_64"
            fi
            ;;
        linux)
            cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_NAME=Linux"
            if [ "${arch}" = "arm64" ]; then
                cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_PROCESSOR=aarch64"
            else
                cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_PROCESSOR=x86_64"
            fi
            ;;
        windows)
            cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_NAME=Windows"
            if [ "${arch}" = "arm64" ]; then
                cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_PROCESSOR=ARM64"
            else
                cmake_flags="${cmake_flags} -DCMAKE_SYSTEM_PROCESSOR=AMD64"
            fi
            # Windows-specific flags for DLL
            cmake_flags="${cmake_flags} -DCMAKE_SHARED_LIBRARY_PREFIX=''"
            local win_defines="-DWINVER=0x0A00 -D_WIN32_WINNT=0x0A00 -DNTDDI_VERSION=0x0A000000 -DGGML_WIN32_DISABLE_THREAD_PRIORITY"
            cmake_cflags="${cmake_cflags:+${cmake_cflags} }${win_defines}"
            cmake_cxxflags="${cmake_cxxflags:+${cmake_cxxflags} }${win_defines}"
            ;;
    esac

    # Run CMake
    CFLAGS="${cmake_cflags}" CXXFLAGS="${cmake_cxxflags}" CC="${cc}" CXX="${cxx}" cmake "${LLAMA_CPP_DIR}/llama.cpp" \
        ${cmake_flags} \
        -DCMAKE_C_COMPILER="${cc}" \
        -DCMAKE_CXX_COMPILER="${cxx}" \
        -DCMAKE_BUILD_TYPE=Release

    # Build
    cmake --build . --config Release -j$(nproc)

    # Copy libraries to output directory
    log_info "Copying llama.cpp libraries to ${output_dir}..."

    case "${platform}" in
        darwin)
            find . -name "*.dylib" -exec cp {} "${output_dir}/" \;
            ;;
        windows)
            find . -name "*.dll" -exec cp {} "${output_dir}/" \;
            ;;
        *)
            find . -name "*.so*" -exec cp {} "${output_dir}/" \;
            ;;
    esac

    log_info "llama.cpp build complete for ${platform}-${arch}"
}

build_llama_shim() {
    local platform=$1
    local arch=$2
    local cc=$3

    local output_dir="${DIST_LIBS_DIR}/${platform}-${arch}"
    local shim_src="${PROJECT_ROOT}/internal/llama_shim/llama_shim.c"
    local shim_inc="${PROJECT_ROOT}/internal/llama_shim"

    log_info "Building libllama_shim for ${platform}-${arch}..."

    if [ ! -f "${shim_src}" ]; then
        log_error "llama shim source not found at ${shim_src}"
        return 1
    fi

    case "${platform}" in
        linux)
            "${cc}" -shared -fPIC -O3 \
                -I"${shim_inc}" \
                -L"${output_dir}" -lllama \
                -Wl,-rpath,'$ORIGIN' \
                -o "${output_dir}/libllama_shim.so" \
                "${shim_src}" -lm
            ;;
        darwin)
            "${cc}" -dynamiclib -O3 \
                -I"${shim_inc}" \
                -L"${output_dir}" -lllama \
                -Wl,-rpath,@loader_path \
                -Wl,-install_name,@rpath/libllama_shim.dylib \
                -o "${output_dir}/libllama_shim.dylib" \
                "${shim_src}" -lm
            ;;
        windows)
            log_warn "Skipping libllama_shim for Windows (not currently supported)"
            ;;
        *)
            log_warn "Unknown platform ${platform}; skipping libllama_shim"
            ;;
    esac

    log_info "libllama_shim build complete for ${platform}-${arch}"
}

# check_surrealdb_major fails when ${SURREALDB_DIR}/surrealdb_embedded_rs/Cargo.toml
# depends on a surrealdb crate whose major is not ${EXPECTED_SURREALDB_MAJOR}.
check_surrealdb_major() {
    local cargo="${SURREALDB_DIR}/surrealdb_embedded_rs/Cargo.toml"
    if [ ! -f "${cargo}" ]; then
        log_error "surrealdb-embedded Cargo.toml not found at ${cargo}"
        return 1
    fi
    # Matches `surrealdb = "3.2.4"` and `surrealdb = { version = "=4.0.1", ... }`.
    local line version major
    line=$(grep -E '^[[:space:]]*surrealdb[[:space:]]*=' "${cargo}" | head -1)
    version=$(printf '%s\n' "${line}" | sed -nE 's/.*"[=^~<>]*([0-9]+(\.[0-9]+)*)".*/\1/p')
    major="${version%%.*}"
    if [ -z "${major}" ]; then
        log_error "cannot read the surrealdb crate version from ${cargo} (line: ${line:-none})"
        return 1
    fi
    if [ "${major}" != "${EXPECTED_SURREALDB_MAJOR}" ]; then
        log_error "SURREALDB_DIR=${SURREALDB_DIR} builds the surrealdb crate ${version} (major ${major}),"
        log_error "but this branch expects major ${EXPECTED_SURREALDB_MAJOR}."
        if [ "${EXPECTED_SURREALDB_MAJOR}" = "4" ]; then
            log_error "Point it at the 4.x wrapper: SURREALDB_DIR=/www/MCP/Remembrances/surrealdb-embedded-v4"
        fi
        return 1
    fi
    log_info "surrealdb-embedded at ${SURREALDB_DIR} links surrealdb ${version} (major ${major}, as expected)"
}

# Function to build surrealdb-embedded for a specific platform
build_surrealdb_embedded() {
    local platform=$1
    local arch=$2

    log_info "Building surrealdb-embedded for ${platform}-${arch}..."

    local output_dir="${DIST_LIBS_DIR}/${platform}-${arch}"
    mkdir -p "${output_dir}"

    # Check if surrealdb-embedded source exists
    if [ ! -d "${SURREALDB_DIR}/surrealdb_embedded_rs" ]; then
        log_error "surrealdb-embedded source not found at ${SURREALDB_DIR}"
        return 1
    fi

    check_surrealdb_major || return 1

    cd "${SURREALDB_DIR}/surrealdb_embedded_rs"

    # Set Rust target based on platform and arch
    local rust_target=""
    case "${platform}-${arch}" in
        linux-amd64)
            rust_target="x86_64-unknown-linux-gnu"
            ;;
        linux-arm64)
            rust_target="aarch64-unknown-linux-gnu"
            ;;
        darwin-amd64)
            rust_target="x86_64-apple-darwin"
            ;;
        darwin-arm64)
            rust_target="aarch64-apple-darwin"
            ;;
        windows-amd64)
            rust_target="x86_64-pc-windows-gnu"
            ;;
        windows-arm64)
            rust_target="aarch64-pc-windows-gnu"
            ;;
        *)
            log_error "Unsupported platform: ${platform}-${arch}"
            return 1
            ;;
    esac

    # Add Rust target if not already installed
    rustup target add "${rust_target}" 2>/dev/null || true

    # Build with cargo
    log_info "Building Rust library for target: ${rust_target}..."

    if [ "${platform}" = "windows" ]; then
        # Prefer the POSIX-threaded MinGW toolchain to get std::thread/condition_variable support.
        if command -v x86_64-w64-mingw32-gcc-posix >/dev/null 2>&1; then
            export CC=x86_64-w64-mingw32-gcc-posix
        elif command -v x86_64-w64-mingw32-gcc >/dev/null 2>&1; then
            export CC=x86_64-w64-mingw32-gcc
        fi

        if command -v x86_64-w64-mingw32-g++-posix >/dev/null 2>&1; then
            export CXX=x86_64-w64-mingw32-g++-posix
        elif command -v x86_64-w64-mingw32-g++ >/dev/null 2>&1; then
            export CXX=x86_64-w64-mingw32-g++
        fi

        if command -v x86_64-w64-mingw32-ar >/dev/null 2>&1; then
            export AR=x86_64-w64-mingw32-ar
        fi

        export CARGO_TARGET_X86_64_PC_WINDOWS_GNU_LINKER="${CXX:-x86_64-w64-mingw32-g++}"
        export CARGO_TARGET_X86_64_PC_WINDOWS_GNU_AR="${AR:-x86_64-w64-mingw32-ar}"

        # Ensure thread support is enabled for libstdc++ on MinGW.
        export CFLAGS="${CFLAGS} -mthreads -D_GLIBCXX_HAS_GTHREADS"
        export CXXFLAGS="${CXXFLAGS} -mthreads -D_GLIBCXX_HAS_GTHREADS"
        export LDFLAGS="${LDFLAGS} -lwinpthread"
    fi

    cargo build --release --target "${rust_target}"

    # Copy library to output directory
    case "${platform}" in
        darwin)
            cp "target/${rust_target}/release/libsurrealdb_embedded_rs.dylib" "${output_dir}/" 2>/dev/null || \
            cp "target/${rust_target}/release/libsurrealdb_embedded_rs.so" "${output_dir}/" || \
            log_warn "Could not find surrealdb library for ${platform}-${arch}"
            ;;
        windows)
            cp "target/${rust_target}/release/surrealdb_embedded_rs.dll" "${output_dir}/" 2>/dev/null || \
            cp "target/${rust_target}/release/libsurrealdb_embedded_rs.dll" "${output_dir}/" || \
            log_warn "Could not find surrealdb library for ${platform}-${arch}"
            ;;
        *)
            cp "target/${rust_target}/release/libsurrealdb_embedded_rs.so" "${output_dir}/" || \
            log_warn "Could not find surrealdb library for ${platform}-${arch}"
            ;;
    esac

    log_info "surrealdb-embedded build complete for ${platform}-${arch}"
}

# Main build function
build_for_platform() {
    local platform=$1
    local arch=$2
    local cc=$3
    local cxx=$4

    log_info "=========================================="
    log_info "Building libraries for ${platform}-${arch}"
    log_info "=========================================="

    # Build llama.cpp
    if [ "${BUILD_LLAMA_CPP}" = "1" ]; then
        build_llama_cpp "${platform}" "${arch}" "${cc}" "${cxx}" || log_error "Failed to build llama.cpp"
    else
        log_warn "Skipping llama.cpp build for ${platform}-${arch} (BUILD_LLAMA_CPP=0)"
    fi

    # Build llama shim (depends on libllama)
    if [ "${BUILD_LLAMA_SHIM}" = "1" ] && [ "${BUILD_LLAMA_CPP}" = "1" ]; then
        build_llama_shim "${platform}" "${arch}" "${cc}" || log_error "Failed to build libllama_shim"
    else
        log_warn "Skipping libllama_shim for ${platform}-${arch} (BUILD_LLAMA_SHIM=0 or BUILD_LLAMA_CPP=0)"
    fi

    # Build surrealdb-embedded
    build_surrealdb_embedded "${platform}" "${arch}" || log_error "Failed to build surrealdb-embedded"

    log_info "Build complete for ${platform}-${arch}"
    log_info ""
}

# Main execution
main() {
    # `build-libs-cross.sh --check-surrealdb` runs only the crate major check.
    if [ "${1:-}" = "--check-surrealdb" ]; then
        check_surrealdb_major
        return $?
    fi
    # Fail before building anything else when the wrapper is the wrong major.
    check_surrealdb_major || exit 1

    log_info "Starting cross-compilation of shared libraries"
    log_info "Project root: ${PROJECT_ROOT}"
    log_info "Output directory: ${DIST_LIBS_DIR}"

    # Create output directory
    mkdir -p "${DIST_LIBS_DIR}"

    # Build for each platform
    # Note: These compilers are available in the goreleaser-cross Docker image

    # Linux amd64
    if should_build_target "linux" "amd64"; then
        build_for_platform "linux" "amd64" "x86_64-linux-gnu-gcc" "x86_64-linux-gnu-g++"
    fi

    # Linux arm64
    if should_build_target "linux" "arm64"; then
        build_for_platform "linux" "arm64" "aarch64-linux-gnu-gcc" "aarch64-linux-gnu-g++"
    fi

    # macOS amd64
    if should_build_target "darwin" "amd64"; then
        build_for_platform "darwin" "amd64" "o64-clang" "o64-clang++"
    fi

    # macOS arm64
    if should_build_target "darwin" "arm64"; then
        build_for_platform "darwin" "arm64" "oa64-clang" "oa64-clang++"
    fi

    # Windows amd64
    if should_build_target "windows" "amd64"; then
        build_for_platform "windows" "amd64" "x86_64-w64-mingw32-gcc" "x86_64-w64-mingw32-g++"
    fi

 
    log_info "=========================================="
    log_info "All libraries built successfully!"
    log_info "=========================================="
    log_info "Libraries are located in: ${DIST_LIBS_DIR}"
    ls -lR "${DIST_LIBS_DIR}"
}

# Run main function
main "$@"
