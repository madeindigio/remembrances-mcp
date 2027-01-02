# Results

Written by `bench.py`; do not edit. Definitions and limits are in the README.

Date 2027-01-01. Engine surrealdb-4.0.2 (`surrealdb/surrealdb:v4.0`, sha256:78f3d9b702c9c5b4d8b3906d53b9936c641d20c6427a1414978deda5523f47a6). Python 3.12.3, numpy 2.5.5. Seed 20270101. Frozen data 3f814759173ac205.

| model | back end | tag or file | quantisation | digest |
|---|---|---|---|---|
| nomic | Ollama-compatible API 1.7.1 | nomic-embed-text:latest | F16 | 0a109f422b47e3a30ba2b10eca18548e944e8a23073ee3f3e947efcf3c45e59f |
| nomic_q4 | llama-server 0.4.1-dev (build 1, commit 161755f29) | nomic-embed-text-v1.5.Q4_K_M.gguf | Q4_K_M | sha256:d4e388894e09cf3816e8b0896d81d265b55e7a9fff9ab03fe8bf4ef5e11295ac |
| nomic_prefixed | Ollama-compatible API 1.7.1 | nomic-embed-text:latest | F16 | 0a109f422b47e3a30ba2b10eca18548e944e8a23073ee3f3e947efcf3c45e59f |
| bge_m3 | Ollama-compatible API 1.7.1 | bge-m3:latest | F16 | 7907646426070047a77226ac3e684fbbe8410524f7b4a74d02837e43f2146bab |

## 1. Short passages

140 passages. Hits of one three-word probe query per operator: `@1@` 0, `@1,AND@` 0, `@1,OR@` 2.

### Query set `author`: 93 queries

Mean share of query content words present in the answer passage: 0.67

| system | first@1 | R@5 | MRR@10 | nDCG@10 | 95% CI nDCG | empty |
|---|---|---|---|---|---|---|
| bm25:en:OR | 0.688 | 0.728 | 0.745 | 0.731 | 0.647-0.812 | 3 |
| bm25:en_ascii:OR | 0.720 | 0.760 | 0.774 | 0.756 | 0.670-0.835 | 2 |
| bm25:media:OR | 0.720 | 0.760 | 0.774 | 0.756 | 0.673-0.835 | 2 |
| bm25:nostem_ascii:OR | 0.645 | 0.686 | 0.695 | 0.674 | 0.584-0.761 | 2 |
| bm25:es:OR | 0.720 | 0.797 | 0.790 | 0.773 | 0.691-0.848 | 2 |
| bm25:es_ascii_first:OR | 0.720 | 0.797 | 0.790 | 0.773 | 0.694-0.850 | 2 |
| bm25:es_ascii_last:OR | 0.720 | 0.797 | 0.790 | 0.773 | 0.692-0.848 | 2 |
| bm25:es_first+en_ascii:OR | 0.742 | 0.787 | 0.793 | 0.780 | 0.700-0.853 | 2 |
| bm25:es_last+en_ascii:OR | 0.742 | 0.787 | 0.793 | 0.780 | 0.698-0.856 | 2 |
| bm25:es_first+es_last:OR | 0.720 | 0.797 | 0.790 | 0.773 | 0.691-0.849 | 2 |
| bm25:es_first+nostem:OR | 0.710 | 0.765 | 0.771 | 0.756 | 0.674-0.834 | 2 |
| bm25:en:AND | 0.323 | 0.308 | 0.323 | 0.318 | 0.226-0.416 | 63 |
| bm25:en_ascii:AND | 0.387 | 0.367 | 0.387 | 0.380 | 0.286-0.480 | 57 |
| bm25:media:AND | 0.387 | 0.367 | 0.387 | 0.380 | 0.286-0.477 | 57 |
| bm25:nostem_ascii:AND | 0.301 | 0.281 | 0.301 | 0.294 | 0.206-0.389 | 65 |
| bm25:es:AND | 0.409 | 0.378 | 0.409 | 0.398 | 0.300-0.499 | 55 |
| bm25:es_ascii_first:AND | 0.419 | 0.389 | 0.419 | 0.409 | 0.314-0.507 | 54 |
| bm25:es_ascii_last:AND | 0.409 | 0.378 | 0.409 | 0.398 | 0.301-0.495 | 55 |
| bm25:es_first+en_ascii:AND | 0.419 | 0.389 | 0.419 | 0.409 | 0.312-0.509 | 54 |
| bm25:es_last+en_ascii:AND | 0.430 | 0.400 | 0.430 | 0.420 | 0.322-0.520 | 53 |
| bm25:es_first+es_last:AND | 0.430 | 0.400 | 0.430 | 0.420 | 0.322-0.519 | 53 |
| bm25:es_first+nostem:AND | 0.419 | 0.389 | 0.419 | 0.409 | 0.310-0.507 | 54 |
| substr:terms | 0.602 | 0.665 | 0.661 | 0.660 | 0.571-0.746 | 4 |
| substr:whole_query | 0.183 | 0.177 | 0.183 | 0.181 | 0.107-0.265 | 76 |
| vec:nomic | 0.645 | 0.771 | 0.737 | 0.732 | 0.650-0.809 | 0 |
| rrf:nomic+en:AND | 0.667 | 0.771 | 0.748 | 0.740 | 0.655-0.817 | 0 |
| prod:nomic+en:AND | 0.667 | 0.771 | 0.748 | 0.740 | 0.658-0.817 | 0 |
| rrf:nomic+en:OR | 0.677 | 0.738 | 0.753 | 0.738 | 0.655-0.817 | 0 |
| prod:nomic+en:OR | 0.699 | 0.738 | 0.765 | 0.748 | 0.665-0.828 | 0 |
| rrf:nomic+es_ascii_first:AND | 0.677 | 0.771 | 0.748 | 0.742 | 0.660-0.819 | 0 |
| prod:nomic+es_ascii_first:AND | 0.677 | 0.771 | 0.748 | 0.742 | 0.661-0.820 | 0 |
| rrf:nomic+es_ascii_first:OR | 0.720 | 0.776 | 0.789 | 0.769 | 0.688-0.846 | 0 |
| prod:nomic+es_ascii_first:OR | 0.699 | 0.776 | 0.788 | 0.768 | 0.687-0.845 | 0 |
| vec:nomic_q4 | 0.634 | 0.749 | 0.730 | 0.724 | 0.643-0.802 | 0 |
| rrf:nomic_q4+en:AND | 0.667 | 0.749 | 0.748 | 0.737 | 0.654-0.815 | 0 |
| prod:nomic_q4+en:AND | 0.667 | 0.749 | 0.748 | 0.737 | 0.651-0.815 | 0 |
| rrf:nomic_q4+en:OR | 0.667 | 0.733 | 0.750 | 0.739 | 0.655-0.816 | 0 |
| prod:nomic_q4+en:OR | 0.699 | 0.733 | 0.764 | 0.745 | 0.659-0.823 | 0 |
| rrf:nomic_q4+es_ascii_first:AND | 0.677 | 0.749 | 0.748 | 0.739 | 0.658-0.816 | 0 |
| prod:nomic_q4+es_ascii_first:AND | 0.677 | 0.749 | 0.748 | 0.739 | 0.658-0.816 | 0 |
| rrf:nomic_q4+es_ascii_first:OR | 0.710 | 0.771 | 0.781 | 0.764 | 0.685-0.840 | 0 |
| prod:nomic_q4+es_ascii_first:OR | 0.720 | 0.781 | 0.787 | 0.769 | 0.688-0.846 | 0 |
| vec:nomic_prefixed | 0.677 | 0.735 | 0.728 | 0.720 | 0.633-0.801 | 0 |
| rrf:nomic_prefixed+en:AND | 0.699 | 0.746 | 0.744 | 0.735 | 0.648-0.817 | 0 |
| prod:nomic_prefixed+en:AND | 0.699 | 0.746 | 0.744 | 0.735 | 0.650-0.815 | 0 |
| rrf:nomic_prefixed+en:OR | 0.667 | 0.738 | 0.731 | 0.733 | 0.651-0.810 | 0 |
| prod:nomic_prefixed+en:OR | 0.710 | 0.738 | 0.764 | 0.748 | 0.663-0.826 | 0 |
| rrf:nomic_prefixed+es_ascii_first:AND | 0.699 | 0.746 | 0.744 | 0.735 | 0.649-0.814 | 0 |
| prod:nomic_prefixed+es_ascii_first:AND | 0.699 | 0.746 | 0.744 | 0.735 | 0.650-0.816 | 0 |
| rrf:nomic_prefixed+es_ascii_first:OR | 0.699 | 0.781 | 0.767 | 0.762 | 0.682-0.837 | 0 |
| prod:nomic_prefixed+es_ascii_first:OR | 0.720 | 0.781 | 0.787 | 0.770 | 0.689-0.845 | 0 |
| vec:bge_m3 | 0.978 | 0.991 | 1.000 | 0.992 | 0.983-0.998 | 0 |
| rrf:bge_m3+en:AND | 0.978 | 0.991 | 1.000 | 0.992 | 0.984-0.998 | 0 |
| prod:bge_m3+en:AND | 0.978 | 0.991 | 1.000 | 0.992 | 0.983-0.998 | 0 |
| rrf:bge_m3+en:OR | 0.785 | 0.866 | 0.833 | 0.834 | 0.765-0.899 | 0 |
| prod:bge_m3+en:OR | 0.817 | 0.887 | 0.861 | 0.864 | 0.801-0.921 | 0 |
| rrf:bge_m3+es_ascii_first:AND | 0.978 | 0.991 | 1.000 | 0.992 | 0.984-0.998 | 0 |
| prod:bge_m3+es_ascii_first:AND | 0.978 | 0.991 | 1.000 | 0.992 | 0.983-0.998 | 0 |
| rrf:bge_m3+es_ascii_first:OR | 0.796 | 0.887 | 0.865 | 0.859 | 0.794-0.918 | 0 |
| prod:bge_m3+es_ascii_first:OR | 0.839 | 0.925 | 0.896 | 0.894 | 0.838-0.944 | 0 |

Paired comparisons on nDCG@10, set `author` (A - B, Holm over these 18):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| bm25:en:OR | bm25:en:AND | +0.413 | +0.320 to +0.508 | 0.0001 | 0.0018 | 44/0 |
| bm25:es_ascii_first:OR | bm25:en:OR | +0.042 | +0.003 to +0.089 | 0.0562 | 0.4496 | 10/6 |
| bm25:es_ascii_first:OR | bm25:en_ascii:OR | +0.017 | -0.008 to +0.049 | 0.2573 | 1.0000 | 7/4 |
| bm25:es_ascii_first:OR | bm25:nostem_ascii:OR | +0.099 | +0.048 to +0.157 | 0.0005 | 0.0055 | 16/4 |
| vec:bge_m3 | vec:nomic | +0.260 | +0.183 to +0.342 | 0.0001 | 0.0018 | 36/1 |
| vec:nomic_prefixed | vec:nomic | -0.012 | -0.049 to +0.022 | 0.5447 | 1.0000 | 10/8 |
| vec:bge_m3 | bm25:es_ascii_first:OR | +0.218 | +0.143 to +0.298 | 0.0001 | 0.0018 | 29/1 |
| vec:nomic_q4 | vec:nomic | -0.008 | -0.032 to +0.014 | 0.4990 | 1.0000 | 6/9 |
| rrf:nomic+en:OR | vec:nomic | +0.006 | -0.026 to +0.039 | 0.7114 | 1.0000 | 9/9 |
| rrf:nomic+es_ascii_first:OR | vec:nomic | +0.038 | +0.009 to +0.069 | 0.0138 | 0.1380 | 14/2 |
| prod:nomic+en:OR | vec:nomic | +0.016 | -0.021 to +0.055 | 0.4137 | 1.0000 | 12/8 |
| prod:nomic+es_ascii_first:OR | vec:nomic | +0.037 | +0.007 to +0.069 | 0.0172 | 0.1548 | 14/2 |
| prod:nomic+en:AND | vec:nomic | +0.008 | +0.000 to +0.020 | 0.4980 | 1.0000 | 2/0 |
| rrf:bge_m3+en:OR | vec:bge_m3 | -0.157 | -0.226 to -0.095 | 0.0001 | 0.0018 | 2/23 |
| rrf:bge_m3+es_ascii_first:OR | vec:bge_m3 | -0.132 | -0.195 to -0.074 | 0.0001 | 0.0018 | 3/21 |
| prod:bge_m3+en:OR | vec:bge_m3 | -0.128 | -0.191 to -0.072 | 0.0001 | 0.0018 | 1/20 |
| prod:bge_m3+es_ascii_first:OR | vec:bge_m3 | -0.098 | -0.152 to -0.049 | 0.0003 | 0.0036 | 2/17 |
| prod:bge_m3+en:AND | vec:bge_m3 | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

first@1 per category:

| system | inflection (n=14) | accents (n=12) | acronym (n=10) | code (n=12) | proper_name (n=11) | paraphrase (n=13) | cross_language (n=11) | mixed (n=10) |
|---|---|---|---|---|---|---|---|---|
| bm25:en:OR | 0.79 | 0.75 | 0.90 | 1.00 | 1.00 | 0.08 | 0.09 | 1.00 |
| bm25:en:AND | 0.21 | 0.00 | 0.50 | 0.83 | 0.73 | 0.00 | 0.00 | 0.40 |
| bm25:es_ascii_first:OR | 0.86 | 0.92 | 0.90 | 1.00 | 1.00 | 0.08 | 0.09 | 1.00 |
| bm25:es_ascii_first:AND | 0.43 | 0.25 | 0.70 | 0.83 | 0.82 | 0.00 | 0.00 | 0.40 |
| vec:nomic | 0.64 | 0.92 | 0.90 | 0.83 | 1.00 | 0.00 | 0.00 | 1.00 |
| vec:nomic_q4 | 0.64 | 0.92 | 0.90 | 0.92 | 1.00 | 0.00 | 0.00 | 0.80 |
| vec:nomic_prefixed | 0.79 | 1.00 | 0.90 | 0.92 | 1.00 | 0.00 | 0.00 | 0.90 |
| vec:bge_m3 | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 1.00 | 0.91 | 1.00 |
| rrf:nomic+en:AND | 0.64 | 0.92 | 0.90 | 1.00 | 1.00 | 0.00 | 0.00 | 1.00 |
| rrf:nomic+en:OR | 0.79 | 0.83 | 0.90 | 0.92 | 1.00 | 0.00 | 0.09 | 1.00 |
| rrf:nomic+es_ascii_first:OR | 0.86 | 0.92 | 0.90 | 0.92 | 1.00 | 0.08 | 0.18 | 1.00 |
| prod:nomic+en:AND | 0.64 | 0.92 | 0.90 | 1.00 | 1.00 | 0.00 | 0.00 | 1.00 |
| prod:nomic+en:OR | 0.79 | 0.92 | 0.90 | 0.92 | 1.00 | 0.08 | 0.09 | 1.00 |
| prod:nomic+es_ascii_first:OR | 0.79 | 0.92 | 0.90 | 0.92 | 1.00 | 0.08 | 0.09 | 1.00 |
| rrf:bge_m3+en:AND | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 1.00 | 0.91 | 1.00 |
| rrf:bge_m3+en:OR | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 0.15 | 0.27 | 1.00 |
| rrf:bge_m3+es_ascii_first:OR | 1.00 | 0.92 | 0.90 | 1.00 | 1.00 | 0.23 | 0.36 | 1.00 |
| prod:bge_m3+en:AND | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 1.00 | 0.91 | 1.00 |
| prod:bge_m3+en:OR | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 0.38 | 0.27 | 1.00 |
| prod:bge_m3+es_ascii_first:OR | 1.00 | 0.92 | 1.00 | 1.00 | 1.00 | 0.46 | 0.36 | 1.00 |

recall@5 per category:

| system | inflection (n=14) | accents (n=12) | acronym (n=10) | code (n=12) | proper_name (n=11) | paraphrase (n=13) | cross_language (n=11) | mixed (n=10) |
|---|---|---|---|---|---|---|---|---|
| bm25:en:OR | 0.89 | 0.81 | 1.00 | 1.00 | 1.00 | 0.19 | 0.09 | 0.90 |
| bm25:en:AND | 0.21 | 0.00 | 0.50 | 0.83 | 0.65 | 0.00 | 0.00 | 0.35 |
| bm25:es_ascii_first:OR | 0.96 | 0.97 | 1.00 | 1.00 | 1.00 | 0.35 | 0.23 | 0.90 |
| bm25:es_ascii_first:AND | 0.36 | 0.25 | 0.70 | 0.83 | 0.70 | 0.00 | 0.00 | 0.35 |
| vec:nomic | 0.89 | 0.97 | 1.00 | 1.00 | 1.00 | 0.27 | 0.23 | 0.85 |
| vec:nomic_q4 | 0.89 | 0.97 | 1.00 | 1.00 | 1.00 | 0.12 | 0.23 | 0.85 |
| vec:nomic_prefixed | 0.86 | 0.94 | 1.00 | 1.00 | 1.00 | 0.23 | 0.14 | 0.75 |
| vec:bge_m3 | 1.00 | 0.93 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| rrf:nomic+en:AND | 0.89 | 0.97 | 1.00 | 1.00 | 1.00 | 0.27 | 0.23 | 0.85 |
| rrf:nomic+en:OR | 0.93 | 0.93 | 1.00 | 1.00 | 1.00 | 0.12 | 0.14 | 0.85 |
| rrf:nomic+es_ascii_first:OR | 0.93 | 0.97 | 1.00 | 1.00 | 1.00 | 0.27 | 0.23 | 0.85 |
| prod:nomic+en:AND | 0.89 | 0.97 | 1.00 | 1.00 | 1.00 | 0.27 | 0.23 | 0.85 |
| prod:nomic+en:OR | 0.93 | 0.93 | 1.00 | 1.00 | 1.00 | 0.12 | 0.14 | 0.85 |
| prod:nomic+es_ascii_first:OR | 0.93 | 0.97 | 1.00 | 1.00 | 1.00 | 0.27 | 0.23 | 0.85 |
| rrf:bge_m3+en:AND | 1.00 | 0.93 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| rrf:bge_m3+en:OR | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 0.54 | 0.55 | 0.90 |
| rrf:bge_m3+es_ascii_first:OR | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 0.62 | 0.64 | 0.90 |
| prod:bge_m3+en:AND | 1.00 | 0.93 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| prod:bge_m3+en:OR | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 0.62 | 0.64 | 0.90 |
| prod:bge_m3+es_ascii_first:OR | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 0.77 | 0.73 | 0.90 |

mrr@10 per category:

| system | inflection (n=14) | accents (n=12) | acronym (n=10) | code (n=12) | proper_name (n=11) | paraphrase (n=13) | cross_language (n=11) | mixed (n=10) |
|---|---|---|---|---|---|---|---|---|
| bm25:en:OR | 0.90 | 0.85 | 1.00 | 1.00 | 1.00 | 0.18 | 0.09 | 1.00 |
| bm25:en:AND | 0.21 | 0.00 | 0.50 | 0.83 | 0.73 | 0.00 | 0.00 | 0.40 |
| bm25:es_ascii_first:OR | 0.96 | 1.00 | 1.00 | 1.00 | 1.00 | 0.23 | 0.18 | 1.00 |
| bm25:es_ascii_first:AND | 0.43 | 0.25 | 0.70 | 0.83 | 0.82 | 0.00 | 0.00 | 0.40 |
| vec:nomic | 0.86 | 1.00 | 1.00 | 0.92 | 1.00 | 0.11 | 0.10 | 1.00 |
| vec:nomic_q4 | 0.82 | 1.00 | 1.00 | 0.96 | 1.00 | 0.14 | 0.11 | 0.88 |
| vec:nomic_prefixed | 0.86 | 1.00 | 1.00 | 0.96 | 1.00 | 0.12 | 0.05 | 0.90 |
| vec:bge_m3 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| rrf:nomic+en:AND | 0.86 | 1.00 | 1.00 | 1.00 | 1.00 | 0.11 | 0.10 | 1.00 |
| rrf:nomic+en:OR | 0.93 | 0.96 | 1.00 | 0.96 | 1.00 | 0.13 | 0.12 | 1.00 |
| rrf:nomic+es_ascii_first:OR | 0.93 | 1.00 | 1.00 | 0.96 | 1.00 | 0.22 | 0.27 | 1.00 |
| prod:nomic+en:AND | 0.86 | 1.00 | 1.00 | 1.00 | 1.00 | 0.11 | 0.10 | 1.00 |
| prod:nomic+en:OR | 0.94 | 1.00 | 1.00 | 0.96 | 1.00 | 0.17 | 0.11 | 1.00 |
| prod:nomic+es_ascii_first:OR | 0.94 | 1.00 | 1.00 | 0.96 | 1.00 | 0.24 | 0.23 | 1.00 |
| rrf:bge_m3+en:AND | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| rrf:bge_m3+en:OR | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 0.33 | 0.38 | 1.00 |
| rrf:bge_m3+es_ascii_first:OR | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 0.44 | 0.52 | 1.00 |
| prod:bge_m3+en:AND | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 |
| prod:bge_m3+en:OR | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 0.52 | 0.39 | 1.00 |
| prod:bge_m3+es_ascii_first:OR | 1.00 | 1.00 | 1.00 | 1.00 | 1.00 | 0.65 | 0.54 | 1.00 |

ndcg@10 per category:

| system | inflection (n=14) | accents (n=12) | acronym (n=10) | code (n=12) | proper_name (n=11) | paraphrase (n=13) | cross_language (n=11) | mixed (n=10) |
|---|---|---|---|---|---|---|---|---|
| bm25:en:OR | 0.90 | 0.82 | 0.98 | 1.00 | 1.00 | 0.15 | 0.09 | 0.97 |
| bm25:en:AND | 0.21 | 0.00 | 0.50 | 0.83 | 0.70 | 0.00 | 0.00 | 0.38 |
| bm25:es_ascii_first:OR | 0.95 | 0.97 | 0.97 | 1.00 | 1.00 | 0.21 | 0.16 | 0.97 |
| bm25:es_ascii_first:AND | 0.40 | 0.25 | 0.70 | 0.83 | 0.78 | 0.00 | 0.00 | 0.38 |
| vec:nomic | 0.83 | 0.97 | 0.98 | 0.94 | 1.00 | 0.16 | 0.11 | 0.95 |
| vec:nomic_q4 | 0.80 | 0.97 | 0.98 | 0.97 | 1.00 | 0.16 | 0.12 | 0.86 |
| vec:nomic_prefixed | 0.83 | 0.97 | 0.98 | 0.97 | 1.00 | 0.17 | 0.05 | 0.85 |
| vec:bge_m3 | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 1.00 | 0.98 | 0.99 |
| rrf:nomic+en:AND | 0.83 | 0.97 | 0.98 | 1.00 | 1.00 | 0.16 | 0.11 | 0.95 |
| rrf:nomic+en:OR | 0.90 | 0.93 | 0.98 | 0.97 | 1.00 | 0.12 | 0.13 | 0.95 |
| rrf:nomic+es_ascii_first:OR | 0.91 | 0.97 | 0.98 | 0.97 | 1.00 | 0.23 | 0.21 | 0.95 |
| prod:nomic+en:AND | 0.83 | 0.97 | 0.98 | 1.00 | 1.00 | 0.16 | 0.11 | 0.95 |
| prod:nomic+en:OR | 0.91 | 0.96 | 0.98 | 0.97 | 1.00 | 0.17 | 0.10 | 0.96 |
| prod:nomic+es_ascii_first:OR | 0.91 | 0.97 | 0.98 | 0.97 | 1.00 | 0.24 | 0.17 | 0.96 |
| rrf:bge_m3+en:AND | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 1.00 | 0.98 | 0.99 |
| rrf:bge_m3+en:OR | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 0.35 | 0.44 | 0.97 |
| rrf:bge_m3+es_ascii_first:OR | 1.00 | 0.97 | 0.98 | 1.00 | 1.00 | 0.47 | 0.51 | 0.97 |
| prod:bge_m3+en:AND | 1.00 | 0.96 | 1.00 | 1.00 | 1.00 | 1.00 | 0.98 | 0.99 |
| prod:bge_m3+en:OR | 0.99 | 0.97 | 1.00 | 1.00 | 1.00 | 0.55 | 0.46 | 0.97 |
| prod:bge_m3+es_ascii_first:OR | 0.99 | 0.98 | 1.00 | 1.00 | 1.00 | 0.68 | 0.55 | 0.97 |

### Query set `topic`: 140 queries

Mean share of query content words present in the answer passage: 0.40

| system | first@1 | R@5 | MRR@10 | nDCG@10 | 95% CI nDCG | empty |
|---|---|---|---|---|---|---|
| bm25:en:OR | 0.414 | 0.626 | 0.554 | 0.562 | 0.493-0.631 | 2 |
| bm25:en_ascii:OR | 0.450 | 0.655 | 0.587 | 0.594 | 0.525-0.662 | 0 |
| bm25:media:OR | 0.450 | 0.655 | 0.587 | 0.594 | 0.524-0.661 | 0 |
| bm25:nostem_ascii:OR | 0.443 | 0.610 | 0.566 | 0.559 | 0.486-0.631 | 1 |
| bm25:es:OR | 0.471 | 0.683 | 0.593 | 0.609 | 0.542-0.675 | 0 |
| bm25:es_ascii_first:OR | 0.486 | 0.683 | 0.603 | 0.616 | 0.550-0.683 | 0 |
| bm25:es_ascii_last:OR | 0.471 | 0.690 | 0.597 | 0.614 | 0.547-0.681 | 0 |
| bm25:es_first+en_ascii:OR | 0.500 | 0.676 | 0.616 | 0.621 | 0.553-0.688 | 0 |
| bm25:es_last+en_ascii:OR | 0.493 | 0.676 | 0.613 | 0.621 | 0.551-0.686 | 0 |
| bm25:es_first+es_last:OR | 0.479 | 0.683 | 0.599 | 0.614 | 0.547-0.678 | 0 |
| bm25:es_first+nostem:OR | 0.493 | 0.665 | 0.613 | 0.613 | 0.543-0.681 | 0 |
| bm25:en:AND | 0.007 | 0.002 | 0.007 | 0.005 | 0.000-0.016 | 139 |
| bm25:en_ascii:AND | 0.007 | 0.002 | 0.007 | 0.005 | 0.000-0.016 | 139 |
| bm25:media:AND | 0.007 | 0.002 | 0.007 | 0.005 | 0.000-0.016 | 139 |
| bm25:nostem_ascii:AND | 0.007 | 0.002 | 0.007 | 0.005 | 0.000-0.016 | 139 |
| bm25:es:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| bm25:es_ascii_first:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| bm25:es_ascii_last:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.033 | 138 |
| bm25:es_first+en_ascii:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| bm25:es_last+en_ascii:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| bm25:es_first+es_last:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| bm25:es_first+nostem:AND | 0.014 | 0.010 | 0.014 | 0.012 | 0.000-0.032 | 138 |
| substr:terms | 0.279 | 0.433 | 0.381 | 0.386 | 0.318-0.456 | 3 |
| substr:whole_query | 0.000 | 0.000 | 0.000 | 0.000 | 0.000-0.000 | 140 |
| vec:nomic | 0.507 | 0.695 | 0.617 | 0.626 | 0.559-0.692 | 0 |
| rrf:nomic+en:AND | 0.507 | 0.695 | 0.617 | 0.626 | 0.559-0.692 | 0 |
| prod:nomic+en:AND | 0.507 | 0.695 | 0.617 | 0.626 | 0.557-0.692 | 0 |
| rrf:nomic+en:OR | 0.493 | 0.690 | 0.627 | 0.624 | 0.555-0.691 | 0 |
| prod:nomic+en:OR | 0.514 | 0.687 | 0.639 | 0.638 | 0.569-0.705 | 0 |
| rrf:nomic+es_ascii_first:AND | 0.507 | 0.695 | 0.617 | 0.626 | 0.559-0.692 | 0 |
| prod:nomic+es_ascii_first:AND | 0.507 | 0.695 | 0.617 | 0.626 | 0.559-0.692 | 0 |
| rrf:nomic+es_ascii_first:OR | 0.514 | 0.719 | 0.655 | 0.655 | 0.590-0.720 | 0 |
| prod:nomic+es_ascii_first:OR | 0.564 | 0.719 | 0.683 | 0.680 | 0.613-0.743 | 0 |
| vec:nomic_q4 | 0.479 | 0.644 | 0.585 | 0.601 | 0.535-0.668 | 0 |
| rrf:nomic_q4+en:AND | 0.479 | 0.644 | 0.585 | 0.601 | 0.534-0.669 | 0 |
| prod:nomic_q4+en:AND | 0.479 | 0.644 | 0.585 | 0.601 | 0.534-0.667 | 0 |
| rrf:nomic_q4+en:OR | 0.500 | 0.673 | 0.620 | 0.620 | 0.551-0.689 | 0 |
| prod:nomic_q4+en:OR | 0.521 | 0.694 | 0.638 | 0.639 | 0.570-0.705 | 0 |
| rrf:nomic_q4+es_ascii_first:AND | 0.479 | 0.644 | 0.585 | 0.601 | 0.533-0.668 | 0 |
| prod:nomic_q4+es_ascii_first:AND | 0.479 | 0.644 | 0.585 | 0.601 | 0.533-0.669 | 0 |
| rrf:nomic_q4+es_ascii_first:OR | 0.536 | 0.701 | 0.657 | 0.658 | 0.593-0.725 | 0 |
| prod:nomic_q4+es_ascii_first:OR | 0.564 | 0.723 | 0.679 | 0.680 | 0.614-0.744 | 0 |
| vec:nomic_prefixed | 0.514 | 0.669 | 0.619 | 0.627 | 0.559-0.695 | 0 |
| rrf:nomic_prefixed+en:AND | 0.514 | 0.669 | 0.619 | 0.627 | 0.559-0.695 | 0 |
| prod:nomic_prefixed+en:AND | 0.514 | 0.669 | 0.619 | 0.627 | 0.559-0.695 | 0 |
| rrf:nomic_prefixed+en:OR | 0.514 | 0.680 | 0.632 | 0.630 | 0.560-0.699 | 0 |
| prod:nomic_prefixed+en:OR | 0.529 | 0.683 | 0.639 | 0.635 | 0.563-0.704 | 0 |
| rrf:nomic_prefixed+es_ascii_first:AND | 0.514 | 0.669 | 0.619 | 0.627 | 0.560-0.694 | 0 |
| prod:nomic_prefixed+es_ascii_first:AND | 0.514 | 0.669 | 0.619 | 0.627 | 0.558-0.696 | 0 |
| rrf:nomic_prefixed+es_ascii_first:OR | 0.529 | 0.708 | 0.658 | 0.656 | 0.588-0.721 | 0 |
| prod:nomic_prefixed+es_ascii_first:OR | 0.571 | 0.726 | 0.676 | 0.673 | 0.605-0.738 | 0 |
| vec:bge_m3 | 0.886 | 0.939 | 0.957 | 0.946 | 0.922-0.967 | 0 |
| rrf:bge_m3+en:AND | 0.886 | 0.939 | 0.957 | 0.946 | 0.922-0.967 | 0 |
| prod:bge_m3+en:AND | 0.886 | 0.939 | 0.957 | 0.946 | 0.922-0.967 | 0 |
| rrf:bge_m3+en:OR | 0.614 | 0.769 | 0.728 | 0.727 | 0.666-0.788 | 0 |
| prod:bge_m3+en:OR | 0.714 | 0.782 | 0.783 | 0.776 | 0.714-0.835 | 0 |
| rrf:bge_m3+es_ascii_first:AND | 0.886 | 0.939 | 0.957 | 0.946 | 0.922-0.967 | 0 |
| prod:bge_m3+es_ascii_first:AND | 0.886 | 0.939 | 0.957 | 0.946 | 0.923-0.967 | 0 |
| rrf:bge_m3+es_ascii_first:OR | 0.664 | 0.783 | 0.759 | 0.759 | 0.698-0.817 | 0 |
| prod:bge_m3+es_ascii_first:OR | 0.757 | 0.804 | 0.817 | 0.805 | 0.746-0.859 | 0 |

Paired comparisons on nDCG@10, set `topic` (A - B, Holm over these 18):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| bm25:en:OR | bm25:en:AND | +0.557 | +0.488 to +0.626 | 0.0001 | 0.0018 | 100/0 |
| bm25:es_ascii_first:OR | bm25:en:OR | +0.054 | +0.017 to +0.094 | 0.0047 | 0.0517 | 19/19 |
| bm25:es_ascii_first:OR | bm25:en_ascii:OR | +0.022 | -0.010 to +0.057 | 0.2123 | 1.0000 | 13/20 |
| bm25:es_ascii_first:OR | bm25:nostem_ascii:OR | +0.058 | +0.013 to +0.105 | 0.0123 | 0.1230 | 23/22 |
| vec:bge_m3 | vec:nomic | +0.320 | +0.256 to +0.385 | 0.0001 | 0.0018 | 77/7 |
| vec:nomic_prefixed | vec:nomic | +0.001 | -0.029 to +0.030 | 0.9674 | 1.0000 | 24/23 |
| vec:bge_m3 | bm25:es_ascii_first:OR | +0.330 | +0.267 to +0.392 | 0.0001 | 0.0018 | 78/4 |
| vec:nomic_q4 | vec:nomic | -0.025 | -0.053 to +0.001 | 0.0727 | 0.5815 | 17/32 |
| rrf:nomic+en:OR | vec:nomic | -0.002 | -0.052 to +0.046 | 0.9264 | 1.0000 | 31/28 |
| rrf:nomic+es_ascii_first:OR | vec:nomic | +0.029 | -0.010 to +0.067 | 0.1447 | 1.0000 | 32/24 |
| prod:nomic+en:OR | vec:nomic | +0.012 | -0.040 to +0.063 | 0.6707 | 1.0000 | 31/29 |
| prod:nomic+es_ascii_first:OR | vec:nomic | +0.053 | +0.011 to +0.096 | 0.0140 | 0.1260 | 32/22 |
| prod:nomic+en:AND | vec:nomic | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |
| rrf:bge_m3+en:OR | vec:bge_m3 | -0.219 | -0.278 to -0.162 | 0.0001 | 0.0018 | 6/57 |
| rrf:bge_m3+es_ascii_first:OR | vec:bge_m3 | -0.187 | -0.242 to -0.134 | 0.0001 | 0.0018 | 8/52 |
| prod:bge_m3+en:OR | vec:bge_m3 | -0.170 | -0.227 to -0.116 | 0.0001 | 0.0018 | 6/42 |
| prod:bge_m3+es_ascii_first:OR | vec:bge_m3 | -0.141 | -0.194 to -0.092 | 0.0001 | 0.0018 | 7/37 |
| prod:bge_m3+en:AND | vec:bge_m3 | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

first@1 per category:

| system | chatty (n=28) | typo (n=28) | phrase (n=28) | keywords (n=28) | question (n=28) |
|---|---|---|---|---|---|
| bm25:en:OR | 0.18 | 0.50 | 0.54 | 0.29 | 0.57 |
| bm25:en:AND | 0.00 | 0.00 | 0.04 | 0.00 | 0.00 |
| bm25:es_ascii_first:OR | 0.21 | 0.57 | 0.61 | 0.46 | 0.57 |
| bm25:es_ascii_first:AND | 0.00 | 0.00 | 0.04 | 0.04 | 0.00 |
| vec:nomic | 0.39 | 0.61 | 0.57 | 0.50 | 0.46 |
| vec:nomic_q4 | 0.32 | 0.54 | 0.50 | 0.57 | 0.46 |
| vec:nomic_prefixed | 0.29 | 0.57 | 0.64 | 0.57 | 0.50 |
| vec:bge_m3 | 0.89 | 0.79 | 0.96 | 0.79 | 1.00 |
| rrf:nomic+en:AND | 0.39 | 0.61 | 0.57 | 0.50 | 0.46 |
| rrf:nomic+en:OR | 0.18 | 0.61 | 0.64 | 0.50 | 0.54 |
| rrf:nomic+es_ascii_first:OR | 0.25 | 0.61 | 0.68 | 0.50 | 0.54 |
| prod:nomic+en:AND | 0.39 | 0.61 | 0.57 | 0.50 | 0.46 |
| prod:nomic+en:OR | 0.32 | 0.61 | 0.64 | 0.50 | 0.50 |
| prod:nomic+es_ascii_first:OR | 0.39 | 0.64 | 0.71 | 0.54 | 0.54 |
| rrf:bge_m3+en:AND | 0.89 | 0.79 | 0.96 | 0.79 | 1.00 |
| rrf:bge_m3+en:OR | 0.39 | 0.68 | 0.71 | 0.57 | 0.71 |
| rrf:bge_m3+es_ascii_first:OR | 0.50 | 0.71 | 0.75 | 0.64 | 0.71 |
| prod:bge_m3+en:AND | 0.89 | 0.79 | 0.96 | 0.79 | 1.00 |
| prod:bge_m3+en:OR | 0.54 | 0.71 | 0.86 | 0.64 | 0.82 |
| prod:bge_m3+es_ascii_first:OR | 0.64 | 0.75 | 0.86 | 0.68 | 0.86 |

recall@5 per category:

| system | chatty (n=28) | typo (n=28) | phrase (n=28) | keywords (n=28) | question (n=28) |
|---|---|---|---|---|---|
| bm25:en:OR | 0.48 | 0.70 | 0.74 | 0.56 | 0.66 |
| bm25:en:AND | 0.00 | 0.00 | 0.01 | 0.00 | 0.00 |
| bm25:es_ascii_first:OR | 0.51 | 0.73 | 0.77 | 0.67 | 0.73 |
| bm25:es_ascii_first:AND | 0.00 | 0.00 | 0.01 | 0.04 | 0.00 |
| vec:nomic | 0.57 | 0.77 | 0.83 | 0.63 | 0.68 |
| vec:nomic_q4 | 0.53 | 0.68 | 0.77 | 0.65 | 0.59 |
| vec:nomic_prefixed | 0.49 | 0.73 | 0.77 | 0.70 | 0.64 |
| vec:bge_m3 | 0.97 | 0.84 | 0.97 | 0.92 | 1.00 |
| rrf:nomic+en:AND | 0.57 | 0.77 | 0.83 | 0.63 | 0.68 |
| rrf:nomic+en:OR | 0.51 | 0.71 | 0.76 | 0.72 | 0.75 |
| rrf:nomic+es_ascii_first:OR | 0.58 | 0.75 | 0.79 | 0.72 | 0.75 |
| prod:nomic+en:AND | 0.57 | 0.77 | 0.83 | 0.63 | 0.68 |
| prod:nomic+en:OR | 0.49 | 0.71 | 0.77 | 0.68 | 0.77 |
| prod:nomic+es_ascii_first:OR | 0.57 | 0.77 | 0.81 | 0.68 | 0.77 |
| rrf:bge_m3+en:AND | 0.97 | 0.84 | 0.97 | 0.92 | 1.00 |
| rrf:bge_m3+en:OR | 0.58 | 0.75 | 0.83 | 0.85 | 0.84 |
| rrf:bge_m3+es_ascii_first:OR | 0.64 | 0.79 | 0.83 | 0.79 | 0.88 |
| prod:bge_m3+en:AND | 0.97 | 0.84 | 0.97 | 0.92 | 1.00 |
| prod:bge_m3+en:OR | 0.63 | 0.80 | 0.83 | 0.79 | 0.86 |
| prod:bge_m3+es_ascii_first:OR | 0.72 | 0.82 | 0.81 | 0.77 | 0.89 |

mrr@10 per category:

| system | chatty (n=28) | typo (n=28) | phrase (n=28) | keywords (n=28) | question (n=28) |
|---|---|---|---|---|---|
| bm25:en:OR | 0.36 | 0.63 | 0.67 | 0.47 | 0.63 |
| bm25:en:AND | 0.00 | 0.00 | 0.04 | 0.00 | 0.00 |
| bm25:es_ascii_first:OR | 0.39 | 0.68 | 0.72 | 0.57 | 0.65 |
| bm25:es_ascii_first:AND | 0.00 | 0.00 | 0.04 | 0.04 | 0.00 |
| vec:nomic | 0.52 | 0.72 | 0.69 | 0.60 | 0.56 |
| vec:nomic_q4 | 0.48 | 0.64 | 0.63 | 0.65 | 0.53 |
| vec:nomic_prefixed | 0.43 | 0.68 | 0.74 | 0.66 | 0.58 |
| vec:bge_m3 | 0.98 | 0.90 | 0.98 | 0.92 | 1.00 |
| rrf:nomic+en:AND | 0.52 | 0.72 | 0.69 | 0.60 | 0.56 |
| rrf:nomic+en:OR | 0.42 | 0.72 | 0.72 | 0.64 | 0.64 |
| rrf:nomic+es_ascii_first:OR | 0.50 | 0.74 | 0.75 | 0.65 | 0.64 |
| prod:nomic+en:AND | 0.52 | 0.72 | 0.69 | 0.60 | 0.56 |
| prod:nomic+en:OR | 0.47 | 0.71 | 0.75 | 0.65 | 0.61 |
| prod:nomic+es_ascii_first:OR | 0.55 | 0.76 | 0.80 | 0.67 | 0.64 |
| rrf:bge_m3+en:AND | 0.98 | 0.90 | 0.98 | 0.92 | 1.00 |
| rrf:bge_m3+en:OR | 0.55 | 0.77 | 0.78 | 0.79 | 0.75 |
| rrf:bge_m3+es_ascii_first:OR | 0.65 | 0.80 | 0.80 | 0.77 | 0.78 |
| prod:bge_m3+en:AND | 0.98 | 0.90 | 0.98 | 0.92 | 1.00 |
| prod:bge_m3+en:OR | 0.64 | 0.80 | 0.86 | 0.78 | 0.84 |
| prod:bge_m3+es_ascii_first:OR | 0.74 | 0.82 | 0.86 | 0.79 | 0.88 |

ndcg@10 per category:

| system | chatty (n=28) | typo (n=28) | phrase (n=28) | keywords (n=28) | question (n=28) |
|---|---|---|---|---|---|
| bm25:en:OR | 0.35 | 0.64 | 0.69 | 0.48 | 0.65 |
| bm25:en:AND | 0.00 | 0.00 | 0.03 | 0.00 | 0.00 |
| bm25:es_ascii_first:OR | 0.39 | 0.69 | 0.73 | 0.59 | 0.69 |
| bm25:es_ascii_first:AND | 0.00 | 0.00 | 0.03 | 0.04 | 0.00 |
| vec:nomic | 0.51 | 0.69 | 0.72 | 0.61 | 0.59 |
| vec:nomic_q4 | 0.48 | 0.62 | 0.67 | 0.64 | 0.59 |
| vec:nomic_prefixed | 0.44 | 0.68 | 0.75 | 0.66 | 0.61 |
| vec:bge_m3 | 0.96 | 0.88 | 0.98 | 0.91 | 1.00 |
| rrf:nomic+en:AND | 0.51 | 0.69 | 0.72 | 0.61 | 0.59 |
| rrf:nomic+en:OR | 0.39 | 0.69 | 0.73 | 0.64 | 0.67 |
| rrf:nomic+es_ascii_first:OR | 0.48 | 0.71 | 0.76 | 0.65 | 0.67 |
| prod:nomic+en:AND | 0.51 | 0.69 | 0.72 | 0.61 | 0.59 |
| prod:nomic+en:OR | 0.45 | 0.69 | 0.74 | 0.65 | 0.66 |
| prod:nomic+es_ascii_first:OR | 0.52 | 0.74 | 0.79 | 0.66 | 0.69 |
| rrf:bge_m3+en:AND | 0.96 | 0.88 | 0.98 | 0.91 | 1.00 |
| rrf:bge_m3+en:OR | 0.54 | 0.74 | 0.79 | 0.80 | 0.77 |
| rrf:bge_m3+es_ascii_first:OR | 0.62 | 0.77 | 0.80 | 0.80 | 0.80 |
| prod:bge_m3+en:AND | 0.96 | 0.88 | 0.98 | 0.91 | 1.00 |
| prod:bge_m3+en:OR | 0.62 | 0.77 | 0.84 | 0.81 | 0.84 |
| prod:bge_m3+es_ascii_first:OR | 0.70 | 0.79 | 0.84 | 0.81 | 0.88 |

### Vocabulary check: share of word pairs mapped to the same token

| analyzer | accented = typed without accents (n=207) | -ción/-sión singular = plural (n=42) | -cion/-sion without accent = plural (n=42) |
|---|---|---|---|
| en | 0.00 | 0.00 | 0.95 |
| en_ascii | 1.00 | 0.95 | 0.95 |
| media | 1.00 | 0.95 | 0.95 |
| nostem_ascii | 1.00 | 0.00 | 0.00 |
| es | 0.63 | 0.98 | 0.40 |
| es_ascii_first | 1.00 | 0.40 | 0.40 |
| es_ascii_last | 0.72 | 1.00 | 0.40 |

### Near-identical codes (exploratory)

12 code queries over 440 passages (25 clones per target, only the digits differ).

| system | first@1 | R@5 | MRR@10 | nDCG@10 | 95% CI nDCG |
|---|---|---|---|---|---|
| bm25:en:OR | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| bm25:en:AND | 0.833 | 0.833 | 0.833 | 0.833 | 0.583-1.000 |
| vec:nomic | 0.750 | 0.833 | 0.792 | 0.803 | 0.574-1.000 |
| prod:nomic+en:OR | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| prod:nomic+en:AND | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| vec:nomic_q4 | 0.833 | 0.833 | 0.833 | 0.833 | 0.583-1.000 |
| prod:nomic_q4+en:OR | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| prod:nomic_q4+en:AND | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| vec:bge_m3 | 0.917 | 1.000 | 0.958 | 0.969 | 0.908-1.000 |
| prod:bge_m3+en:OR | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |
| prod:bge_m3+en:AND | 1.000 | 1.000 | 1.000 | 1.000 | 1.000-1.000 |

## 2. Long documents

36 documents of 1662 to 5785 words, 1135 pieces of at most 800 bytes with 100 of overlap, 144 queries.

| system | first@1 | R@5 | MRR@10 | nDCG@10 | 95% CI nDCG |
|---|---|---|---|---|---|
| bm25:en:AND | 0.167 | 0.167 | 0.167 | 0.167 | 0.111-0.229 |
| bm25:en:OR | 0.361 | 0.556 | 0.434 | 0.476 | 0.406-0.547 |
| whole:nomic | 0.194 | 0.514 | 0.325 | 0.399 | 0.338-0.458 |
| pieces_only:nomic | 0.361 | 0.562 | 0.448 | 0.507 | 0.438-0.577 |
| whole+pieces:nomic | 0.368 | 0.569 | 0.455 | 0.512 | 0.445-0.581 |
| prod(whole+pieces):nomic+en:AND | 0.368 | 0.569 | 0.455 | 0.512 | 0.445-0.580 |
| prod(whole+pieces):nomic+en:OR | 0.417 | 0.611 | 0.495 | 0.547 | 0.478-0.616 |
| whole+pieces HNSW:nomic | 0.368 | 0.562 | 0.453 | 0.510 | 0.441-0.577 |
| whole:nomic_q4 | 0.188 | 0.424 | 0.299 | 0.374 | 0.314-0.435 |
| pieces_only:nomic_q4 | 0.333 | 0.569 | 0.428 | 0.488 | 0.421-0.553 |
| whole+pieces:nomic_q4 | 0.333 | 0.569 | 0.430 | 0.491 | 0.422-0.559 |
| prod(whole+pieces):nomic_q4+en:AND | 0.340 | 0.569 | 0.434 | 0.493 | 0.426-0.562 |
| prod(whole+pieces):nomic_q4+en:OR | 0.417 | 0.604 | 0.492 | 0.541 | 0.473-0.610 |
| whole+pieces HNSW:nomic_q4 | 0.333 | 0.569 | 0.430 | 0.491 | 0.425-0.557 |
| whole:bge_m3 | 0.632 | 0.903 | 0.748 | 0.798 | 0.750-0.844 |
| pieces_only:bge_m3 | 0.708 | 0.924 | 0.804 | 0.843 | 0.799-0.885 |
| whole+pieces:bge_m3 | 0.708 | 0.931 | 0.808 | 0.849 | 0.806-0.889 |
| prod(whole+pieces):bge_m3+en:AND | 0.708 | 0.931 | 0.808 | 0.849 | 0.806-0.889 |
| prod(whole+pieces):bge_m3+en:OR | 0.549 | 0.750 | 0.632 | 0.679 | 0.613-0.740 |
| whole+pieces HNSW:bge_m3 | 0.708 | 0.931 | 0.808 | 0.849 | 0.805-0.890 |

Paired comparisons on nDCG@10, all long queries (A - B, Holm over these 12):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| whole+pieces:nomic | whole:nomic | +0.114 | +0.062 to +0.169 | 0.0001 | 0.0012 | 55/30 |
| whole+pieces:nomic_q4 | whole:nomic_q4 | +0.117 | +0.061 to +0.175 | 0.0001 | 0.0012 | 57/28 |
| whole+pieces:bge_m3 | whole:bge_m3 | +0.050 | +0.014 to +0.088 | 0.0114 | 0.0684 | 34/17 |
| whole+pieces:nomic | bm25:en:OR | +0.036 | -0.032 to +0.101 | 0.2863 | 0.6083 | 41/36 |
| whole+pieces:nomic_q4 | bm25:en:OR | +0.014 | -0.057 to +0.086 | 0.6833 | 0.6833 | 41/42 |
| whole+pieces:bge_m3 | bm25:en:OR | +0.372 | +0.298 to +0.446 | 0.0001 | 0.0012 | 83/10 |
| whole+pieces:bge_m3 | whole+pieces:nomic | +0.336 | +0.272 to +0.402 | 0.0001 | 0.0012 | 82/6 |
| bm25:en:OR | bm25:en:AND | +0.310 | +0.246 to +0.376 | 0.0001 | 0.0012 | 64/0 |
| whole+pieces:nomic_q4 | whole+pieces:nomic | -0.022 | -0.055 to +0.010 | 0.1920 | 0.6083 | 24/29 |
| prod(whole+pieces):nomic+en:OR | whole+pieces:nomic | +0.035 | -0.011 to +0.083 | 0.1521 | 0.6083 | 28/22 |
| prod(whole+pieces):nomic_q4+en:OR | whole+pieces:nomic_q4 | +0.051 | -0.001 to +0.102 | 0.0566 | 0.2830 | 38/28 |
| prod(whole+pieces):bge_m3+en:OR | whole+pieces:bge_m3 | -0.170 | -0.230 to -0.113 | 0.0001 | 0.0012 | 14/51 |

Whole text plus pieces against whole text, per category (nDCG@10, Holm over these 9):

| A | B | diff | 95% CI | p Holm | wins/losses |
|---|---|---|---|---|---|
| [buried] whole+pieces:nomic | whole:nomic | +0.052 | -0.008 to +0.116 | 0.5644 | 22/17 |
| [buried] whole+pieces:nomic_q4 | whole:nomic_q4 | +0.053 | -0.005 to +0.115 | 0.5489 | 25/13 |
| [buried] whole+pieces:bge_m3 | whole:bge_m3 | +0.050 | -0.010 to +0.110 | 0.5644 | 22/14 |
| [context] whole+pieces:nomic | whole:nomic | +0.333 | +0.205 to +0.461 | 0.0009 | 23/2 |
| [context] whole+pieces:nomic_q4 | whole:nomic_q4 | +0.320 | +0.202 to +0.442 | 0.0009 | 21/2 |
| [context] whole+pieces:bge_m3 | whole:bge_m3 | +0.090 | +0.034 to +0.157 | 0.1022 | 7/0 |
| [overview] whole+pieces:nomic | whole:nomic | +0.019 | -0.062 to +0.101 | 1.0000 | 10/11 |
| [overview] whole+pieces:nomic_q4 | whole:nomic_q4 | +0.043 | -0.096 to +0.183 | 1.0000 | 11/13 |
| [overview] whole+pieces:bge_m3 | whole:bge_m3 | +0.012 | -0.048 to +0.076 | 1.0000 | 5/3 |

first@1 per category:

| system | buried (n=72) | context (n=36) | overview (n=36) |
|---|---|---|---|
| bm25:en:AND | 0.00 | 0.67 | 0.00 |
| bm25:en:OR | 0.12 | 1.00 | 0.19 |
| whole:nomic | 0.11 | 0.33 | 0.22 |
| pieces_only:nomic | 0.14 | 0.92 | 0.25 |
| whole+pieces:nomic | 0.14 | 0.92 | 0.28 |
| whole:nomic_q4 | 0.11 | 0.31 | 0.22 |
| pieces_only:nomic_q4 | 0.14 | 0.78 | 0.28 |
| whole+pieces:nomic_q4 | 0.14 | 0.78 | 0.28 |
| whole:bge_m3 | 0.47 | 0.81 | 0.78 |
| pieces_only:bge_m3 | 0.53 | 1.00 | 0.78 |
| whole+pieces:bge_m3 | 0.53 | 1.00 | 0.78 |

recall@5 per category:

| system | buried (n=72) | context (n=36) | overview (n=36) |
|---|---|---|---|
| bm25:en:AND | 0.00 | 0.67 | 0.00 |
| bm25:en:OR | 0.36 | 1.00 | 0.50 |
| whole:nomic | 0.32 | 0.78 | 0.64 |
| pieces_only:nomic | 0.38 | 0.97 | 0.53 |
| whole+pieces:nomic | 0.39 | 0.97 | 0.53 |
| whole:nomic_q4 | 0.29 | 0.67 | 0.44 |
| pieces_only:nomic_q4 | 0.39 | 0.94 | 0.56 |
| whole+pieces:nomic_q4 | 0.39 | 0.94 | 0.56 |
| whole:bge_m3 | 0.85 | 0.97 | 0.94 |
| pieces_only:bge_m3 | 0.85 | 1.00 | 1.00 |
| whole+pieces:bge_m3 | 0.88 | 1.00 | 0.97 |

mrr@10 per category:

| system | buried (n=72) | context (n=36) | overview (n=36) |
|---|---|---|---|
| bm25:en:AND | 0.00 | 0.67 | 0.00 |
| bm25:en:OR | 0.23 | 1.00 | 0.28 |
| whole:nomic | 0.20 | 0.52 | 0.38 |
| pieces_only:nomic | 0.24 | 0.93 | 0.38 |
| whole+pieces:nomic | 0.24 | 0.93 | 0.40 |
| whole:nomic_q4 | 0.20 | 0.47 | 0.32 |
| pieces_only:nomic_q4 | 0.25 | 0.84 | 0.37 |
| whole+pieces:nomic_q4 | 0.25 | 0.84 | 0.38 |
| whole:bge_m3 | 0.63 | 0.88 | 0.86 |
| pieces_only:bge_m3 | 0.67 | 1.00 | 0.87 |
| whole+pieces:bge_m3 | 0.68 | 1.00 | 0.87 |

ndcg@10 per category:

| system | buried (n=72) | context (n=36) | overview (n=36) |
|---|---|---|---|
| bm25:en:AND | 0.00 | 0.67 | 0.00 |
| bm25:en:OR | 0.29 | 1.00 | 0.33 |
| whole:nomic | 0.27 | 0.61 | 0.45 |
| pieces_only:nomic | 0.31 | 0.94 | 0.46 |
| whole+pieces:nomic | 0.32 | 0.94 | 0.47 |
| whole:nomic_q4 | 0.28 | 0.55 | 0.40 |
| pieces_only:nomic_q4 | 0.32 | 0.87 | 0.44 |
| whole+pieces:nomic_q4 | 0.33 | 0.87 | 0.44 |
| whole:bge_m3 | 0.70 | 0.91 | 0.89 |
| pieces_only:bge_m3 | 0.74 | 1.00 | 0.90 |
| whole+pieces:bge_m3 | 0.75 | 1.00 | 0.90 |

ndcg@10 per where:

| system | buried/early (n=24) | buried/middle (n=24) | buried/late (n=24) | context/late (n=12) | context/early (n=12) | context/middle (n=12) | overview/whole (n=36) |
|---|---|---|---|---|---|---|---|
| bm25:en:AND | 0.00 | 0.00 | 0.00 | 0.67 | 0.67 | 0.67 | 0.00 |
| bm25:en:OR | 0.40 | 0.28 | 0.18 | 1.00 | 1.00 | 1.00 | 0.33 |
| whole:nomic | 0.22 | 0.31 | 0.27 | 0.66 | 0.61 | 0.56 | 0.45 |
| pieces_only:nomic | 0.24 | 0.33 | 0.38 | 1.00 | 0.88 | 0.95 | 0.46 |
| whole+pieces:nomic | 0.24 | 0.34 | 0.38 | 1.00 | 0.88 | 0.95 | 0.47 |
| whole:nomic_q4 | 0.27 | 0.30 | 0.26 | 0.62 | 0.52 | 0.50 | 0.40 |
| pieces_only:nomic_q4 | 0.28 | 0.32 | 0.37 | 0.88 | 0.80 | 0.92 | 0.44 |
| whole+pieces:nomic_q4 | 0.28 | 0.33 | 0.37 | 0.88 | 0.80 | 0.92 | 0.44 |
| whole:bge_m3 | 0.65 | 0.65 | 0.78 | 0.92 | 0.93 | 0.88 | 0.89 |
| pieces_only:bge_m3 | 0.69 | 0.72 | 0.80 | 1.00 | 1.00 | 1.00 | 0.90 |
| whole+pieces:bge_m3 | 0.71 | 0.73 | 0.80 | 1.00 | 1.00 | 1.00 | 0.90 |

Passage level: share of queries whose best piece of the right document contains the full answer, and share where that document is also ranked first.

| model | category | best piece holds the answer | and document first |
|---|---|---|---|
| nomic | buried | 0.08 | 0.04 |
| nomic | context | 0.00 | 0.00 |
| nomic_q4 | buried | 0.08 | 0.03 |
| nomic_q4 | context | 0.00 | 0.00 |
| bge_m3 | buried | 0.57 | 0.33 |
| bge_m3 | context | 0.03 | 0.03 |

Top-10 overlap of the engine's two-read HNSW search with the exact result: nomic 0.997, nomic_q4 0.999, bge_m3 0.996.

## 3. HNSW, exact cosine and latency

Index: `DEFINE INDEX ix ON mem FIELDS embedding HNSW DIMENSION N TYPE F32 DIST COSINE EFC 150 M 12;`, search ef 150, top 10. Every statement carries the product's tenancy predicates. 233 queries (both sets), one client, sequential, over local HTTP; query embedding time is not included.

**Latencies come from a shared developer machine with other work running: compare modes inside one table, do not quote them as product figures.**

Operator probe: with `@1@` inside `(content @1@ $text OR ...)`, the shape of the product's hybrid query, `search::score(1)` is positive for rows that `@1@` alone does not match in 224 of 233 queries, and for exactly the rows `@1,OR@` matches in 233. So the hybrid scores ANY term even though it is written with the all-terms operator.


### bge_m3, 1024 dimensions, 140 rows

HNSW top-10 overlap with exact: 1.000; queries where HNSW returned fewer rows than exact: 0.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 2.0 | 2.8 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 5.1 | 6.7 | 0.524 | 0.667 | 0.630 | 0.630 | 0.731 | 0.562 |
| vector exact | 7.2 | 8.2 | 0.923 | 0.960 | 0.974 | 0.964 | 0.992 | 0.946 |
| vector HNSW | 3.6 | 4.7 | 0.923 | 0.960 | 0.974 | 0.964 | 0.992 | 0.946 |
| hybrid all terms | 13.2 | 15.2 | 0.760 | 0.854 | 0.826 | 0.826 | 0.864 | 0.800 |
| hybrid any term | 11.0 | 12.7 | 0.760 | 0.848 | 0.825 | 0.825 | 0.862 | 0.800 |

Paired comparisons on nDCG@10, bge_m3, 140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |
| text any term | text all terms | +0.500 | +0.443 to +0.555 | 0.0001 | 0.0005 | 144/0 |
| hybrid all terms | vector exact | -0.138 | -0.178 to -0.100 | 0.0001 | 0.0005 | 7/60 |
| hybrid any term | vector exact | -0.139 | -0.180 to -0.101 | 0.0001 | 0.0005 | 7/60 |
| hybrid any term | hybrid all terms | -0.001 | -0.003 to +0.000 | 0.2431 | 0.4862 | 0/3 |

### bge_m3, 1024 dimensions, 20140 rows

HNSW top-10 overlap with exact: 0.510; queries where HNSW returned fewer rows than exact: 0. Insert of the filler with all indexes: 33 s.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 2.0 | 2.9 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 422.1 | 471.9 | 0.506 | 0.669 | 0.616 | 0.616 | 0.720 | 0.546 |
| vector exact | 539.7 | 636.3 | 0.923 | 0.951 | 0.972 | 0.957 | 0.992 | 0.935 |
| vector HNSW | 23.3 | 28.8 | 0.215 | 0.220 | 0.225 | 0.223 | 0.223 | 0.223 |
| hybrid all terms | 1037.7 | 1287.7 | 0.751 | 0.823 | 0.816 | 0.812 | 0.848 | 0.788 |
| hybrid any term | 931.7 | 1249.3 | 0.751 | 0.816 | 0.815 | 0.811 | 0.846 | 0.788 |

Paired comparisons on nDCG@10, bge_m3, 20140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | -0.735 | -0.788 to -0.679 | 0.0001 | 0.0005 | 0/177 |
| text any term | text all terms | +0.486 | +0.429 to +0.542 | 0.0001 | 0.0005 | 140/0 |
| hybrid all terms | vector exact | -0.145 | -0.189 to -0.104 | 0.0001 | 0.0005 | 10/58 |
| hybrid any term | vector exact | -0.147 | -0.191 to -0.105 | 0.0001 | 0.0005 | 10/58 |
| hybrid any term | hybrid all terms | -0.001 | -0.003 to +0.000 | 0.2431 | 0.2431 | 0/3 |

### nomic, 768 dimensions, 140 rows

HNSW top-10 overlap with exact: 1.000; queries where HNSW returned fewer rows than exact: 0.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 1.6 | 2.2 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 4.0 | 5.2 | 0.524 | 0.667 | 0.630 | 0.630 | 0.731 | 0.562 |
| vector exact | 5.5 | 6.4 | 0.562 | 0.725 | 0.665 | 0.668 | 0.732 | 0.626 |
| vector HNSW | 2.8 | 3.2 | 0.562 | 0.725 | 0.665 | 0.668 | 0.732 | 0.626 |
| hybrid all terms | 11.0 | 12.9 | 0.588 | 0.712 | 0.691 | 0.684 | 0.748 | 0.642 |
| hybrid any term | 9.1 | 11.2 | 0.588 | 0.712 | 0.691 | 0.684 | 0.748 | 0.642 |

Paired comparisons on nDCG@10, nomic, 140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |
| text any term | text all terms | +0.500 | +0.443 to +0.555 | 0.0001 | 0.0005 | 144/0 |
| hybrid all terms | vector exact | +0.016 | -0.017 to +0.050 | 0.3555 | 1.0000 | 43/37 |
| hybrid any term | vector exact | +0.016 | -0.017 to +0.050 | 0.3555 | 1.0000 | 43/37 |
| hybrid any term | hybrid all terms | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

### nomic, 768 dimensions, 20140 rows

HNSW top-10 overlap with exact: 0.767; queries where HNSW returned fewer rows than exact: 0. Insert of the filler with all indexes: 25 s.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 2.2 | 3.6 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 349.4 | 411.9 | 0.506 | 0.669 | 0.616 | 0.616 | 0.720 | 0.546 |
| vector exact | 451.9 | 589.5 | 0.511 | 0.582 | 0.580 | 0.571 | 0.697 | 0.488 |
| vector HNSW | 24.0 | 34.4 | 0.094 | 0.094 | 0.102 | 0.098 | 0.124 | 0.081 |
| hybrid all terms | 1140.8 | 1424.0 | 0.588 | 0.687 | 0.672 | 0.664 | 0.738 | 0.614 |
| hybrid any term | 779.1 | 1120.8 | 0.588 | 0.687 | 0.672 | 0.664 | 0.738 | 0.614 |

Paired comparisons on nDCG@10, nomic, 20140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | -0.473 | -0.532 to -0.413 | 0.0001 | 0.0005 | 0/127 |
| text any term | text all terms | +0.486 | +0.429 to +0.542 | 0.0001 | 0.0005 | 140/0 |
| hybrid all terms | vector exact | +0.092 | +0.049 to +0.137 | 0.0002 | 0.0006 | 54/19 |
| hybrid any term | vector exact | +0.092 | +0.049 to +0.137 | 0.0002 | 0.0006 | 54/19 |
| hybrid any term | hybrid all terms | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

### nomic_q4, 768 dimensions, 140 rows

HNSW top-10 overlap with exact: 1.000; queries where HNSW returned fewer rows than exact: 0.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 1.9 | 2.8 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 4.5 | 5.9 | 0.524 | 0.667 | 0.630 | 0.630 | 0.731 | 0.562 |
| vector exact | 6.2 | 7.3 | 0.541 | 0.686 | 0.643 | 0.650 | 0.724 | 0.601 |
| vector HNSW | 3.3 | 4.0 | 0.541 | 0.686 | 0.643 | 0.650 | 0.724 | 0.601 |
| hybrid all terms | 11.8 | 12.9 | 0.592 | 0.710 | 0.690 | 0.684 | 0.748 | 0.642 |
| hybrid any term | 10.6 | 12.4 | 0.592 | 0.710 | 0.690 | 0.684 | 0.748 | 0.642 |

Paired comparisons on nDCG@10, nomic_q4, 140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |
| text any term | text all terms | +0.500 | +0.443 to +0.555 | 0.0001 | 0.0005 | 144/0 |
| hybrid all terms | vector exact | +0.034 | +0.001 to +0.068 | 0.0450 | 0.1800 | 47/36 |
| hybrid any term | vector exact | +0.034 | +0.001 to +0.068 | 0.0450 | 0.1800 | 47/36 |
| hybrid any term | hybrid all terms | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

### nomic_q4, 768 dimensions, 20140 rows

HNSW top-10 overlap with exact: 0.793; queries where HNSW returned fewer rows than exact: 0. Insert of the filler with all indexes: 26 s.

| mode | p50 ms | p95 ms | first@1 | R@5 | MRR@10 | nDCG@10 | nDCG author set | nDCG topic set |
|---|---|---|---|---|---|---|---|---|
| text all terms | 3.2 | 4.6 | 0.133 | 0.124 | 0.133 | 0.130 | 0.318 | 0.005 |
| text any term | 357.4 | 476.1 | 0.506 | 0.669 | 0.616 | 0.616 | 0.720 | 0.546 |
| vector exact | 485.1 | 627.9 | 0.489 | 0.540 | 0.552 | 0.537 | 0.685 | 0.439 |
| vector HNSW | 21.8 | 26.3 | 0.077 | 0.084 | 0.093 | 0.089 | 0.094 | 0.085 |
| hybrid all terms | 1118.7 | 1318.5 | 0.584 | 0.683 | 0.673 | 0.661 | 0.744 | 0.606 |
| hybrid any term | 818.0 | 1203.4 | 0.584 | 0.683 | 0.673 | 0.661 | 0.744 | 0.606 |

Paired comparisons on nDCG@10, nomic_q4, 20140 rows (A - B, Holm over these 5):

| A | B | diff | 95% CI | p | p Holm | wins/losses |
|---|---|---|---|---|---|---|
| vector HNSW | vector exact | -0.449 | -0.508 to -0.389 | 0.0001 | 0.0005 | 0/116 |
| text any term | text all terms | +0.486 | +0.429 to +0.542 | 0.0001 | 0.0005 | 140/0 |
| hybrid all terms | vector exact | +0.124 | +0.080 to +0.169 | 0.0001 | 0.0005 | 63/11 |
| hybrid any term | vector exact | +0.124 | +0.080 to +0.169 | 0.0001 | 0.0005 | 63/11 |
| hybrid any term | hybrid all terms | +0.000 | +0.000 to +0.000 | 1.0000 | 1.0000 | 0/0 |

## 4. Permissions

220 rows in 2 organisations x 2 scopes (40 invalidated), 5 principals, 60 queries: each fact as a question, and each version of its text, including the forbidden and retired ones, as an exact-match query. Predicate under test, read from `internal/storage/tenancy.go`:

    org_id = type::record($__org) AND scope IN $__scopes.map(|$s| type::record($s)) AND valid_to = NONE

This checks the predicates, not the product code that binds them.

| model | mode | searches | forbidden hits | own answer found | forbidden hits without the predicate (control) |
|---|---|---|---|---|---|
| nomic | text all terms | 300 | 0 | 16/40 | 490 |
| nomic | text any term | 300 | 0 | 36/40 | 2524 |
| nomic | vector exact | 300 | 0 | 40/40 | 2564 |
| nomic | vector HNSW | 300 | 0 | 40/40 | 2564 |
| nomic | hybrid all terms | 300 | 0 | 40/40 | 2566 |
| nomic | hybrid any term | 300 | 0 | 40/40 | 2566 |
| nomic | pieces HNSW | 300 | 0 | 40/40 | 9645 |
| nomic_q4 | text all terms | 300 | 0 | 16/40 | 490 |
| nomic_q4 | text any term | 300 | 0 | 36/40 | 2524 |
| nomic_q4 | vector exact | 300 | 0 | 40/40 | 2571 |
| nomic_q4 | vector HNSW | 300 | 0 | 40/40 | 2571 |
| nomic_q4 | hybrid all terms | 300 | 0 | 40/40 | 2557 |
| nomic_q4 | hybrid any term | 300 | 0 | 40/40 | 2557 |
| nomic_q4 | pieces HNSW | 300 | 0 | 40/40 | 9629 |
| bge_m3 | text all terms | 300 | 0 | 16/40 | 490 |
| bge_m3 | text any term | 300 | 0 | 36/40 | 2524 |
| bge_m3 | vector exact | 300 | 0 | 40/40 | 2569 |
| bge_m3 | vector HNSW | 300 | 0 | 40/40 | 2569 |
| bge_m3 | hybrid all terms | 300 | 0 | 40/40 | 2575 |
| bge_m3 | hybrid any term | 300 | 0 | 40/40 | 2576 |
| bge_m3 | pieces HNSW | 300 | 0 | 40/40 | 9868 |

**No forbidden hit.**
