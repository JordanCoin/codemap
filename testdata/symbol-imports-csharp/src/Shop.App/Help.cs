namespace Shop.App;

// Trap: SeasonalDiscount, InMemoryOrderRepository and Customer are only words here.
internal static class Help
{
    public const string Plain = "new CheckoutService()";
    public const string Verbatim = @"C:\Shop\OrderStatus ""Product""";
    public const string Raw = """
        LoyaltyDiscount { OrderLine }
        """;

    // The interpolation hole is code: this one is a real use of Money.
    public static string Banner() => $"Free over {Money.Zero.Amount} {{PriceRules}}";
}
